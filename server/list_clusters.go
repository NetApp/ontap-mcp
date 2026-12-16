package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/netapp/ontap-mcp/ontap"
	"github.com/netapp/ontap-mcp/rest"
	"github.com/netapp/ontap-mcp/tool"
	"golang.org/x/sync/errgroup"
)

const (
	defaultListDeadline    = 20 * time.Second
	defaultListConcurrency = 50
	probeFailureTTL        = 5 * time.Minute

	notCheckedReason = "not checked: deadline reached"
)

type clusterInfo struct {
	Name         string `json:"name"`
	ONTAPVersion string `json:"ontap_version"`
	Model        string `json:"model"`
	Error        string `json:"error,omitempty"`
}

type probeFailure struct {
	reason string
	at     time.Time
}

func (a *App) ListClusters(ctx context.Context, _ *mcp.CallToolRequest, _ tool.ListClusterParams) (*mcp.CallToolResult, any, error) {
	clusters := slices.Sorted(slices.Values(a.cfg.PollersOrdered))

	listCtx, cancel := context.WithTimeout(ctx, a.listDeadline)
	defer cancel()

	infos := make([]clusterInfo, len(clusters))
	var g errgroup.Group
	g.SetLimit(a.listConcurrency)
	for i, name := range clusters {
		g.Go(func() error {
			infos[i] = a.probeCluster(ctx, listCtx, name)
			return nil
		})
	}
	_ = g.Wait()

	data, err := json.Marshal(infos)
	if err != nil {
		return errorResult(err), nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(data)},
		},
	}, nil, nil
}

// probeCluster returns the version and model of a cluster, or a short reason why they are unavailable.
// ctx is the caller's context; listCtx adds the list deadline.
func (a *App) probeCluster(ctx, listCtx context.Context, name string) clusterInfo {
	if remote, ok := a.cachedRemote(name); ok {
		return clusterInfo{Name: name, ONTAPVersion: shortVersion(remote), Model: remote.Model}
	}
	if v, hit := a.probeFailures.Load(name); hit && time.Since(v.(probeFailure).at) < probeFailureTTL {
		return clusterInfo{Name: name, Error: v.(probeFailure).reason}
	}
	if listCtx.Err() != nil {
		return clusterInfo{Name: name, Error: notCheckedReason}
	}
	start := time.Now()
	remote, err := a.getClusterRemote(listCtx, name)
	if err != nil {
		return clusterInfo{Name: name, Error: a.probeFailed(ctx, listCtx, name, start, err)}
	}
	return clusterInfo{Name: name, ONTAPVersion: shortVersion(remote), Model: remote.Model}
}

// probeFailed returns the reason to show for a failed probe, caching it when it describes the cluster.
func (a *App) probeFailed(ctx, listCtx context.Context, name string, start time.Time, err error) string {
	// Cut off by the caller, or by the deadline after a late start: says nothing about the cluster.
	cutOff := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	if cutOff && listCtx.Err() != nil && (ctx.Err() != nil || time.Since(start) < a.listDeadline/2) {
		return notCheckedReason
	}
	reason := shortReason(err)
	a.logger.Warn("failed to fetch cluster info",
		slog.String("cluster", name),
		slog.String("reason", reason),
		slog.String("error", err.Error()))
	a.probeFailures.Store(name, probeFailure{reason: reason, at: time.Now()})
	return reason
}

// shortReason turns a cluster lookup error into a short, fixed label. It never returns raw
// error text, except for credentials errors whose text is fixed by the rest package.
func shortReason(err error) string {
	var (
		clusterErr ontap.ClusterError
		netErr     net.Error
		certErr    *tls.CertificateVerificationError
		opErr      *net.OpError
	)
	switch {
	// Before ErrCredentials: a script stopped by the list deadline did not hit its own timeout.
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.Is(err, rest.ErrCredentials):
		return err.Error()
	case errors.As(err, &clusterErr):
		return fmt.Sprintf("HTTP %d", clusterErr.StatusCode)
	case errors.As(err, &certErr):
		return "TLS: certificate not trusted"
	case errors.As(err, &opErr):
		return "unreachable"
	default:
		return "error (see server log)"
	}
}
