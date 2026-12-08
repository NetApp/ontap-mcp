package rest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/netapp/ontap-mcp/ontap"
)

func (c *Client) CreateClusterPeer(ctx context.Context, destinationClient *Client, sourceCluster, destinationCluster string) error {
	passphrase := rand.Text()

	// Step1: fetch inter cluster LIFs of source cluster
	sourceNodeCount, sourceNodeErr := c.GetNodeCount(ctx)
	if sourceNodeErr != nil {
		return sourceNodeErr
	}

	sourceLIFs, err := c.fetchInterClusterLIFs(ctx, sourceCluster, sourceNodeCount)
	if err != nil {
		return err
	}

	// Step2: fetch inter cluster LIFs of destination cluster
	destinationNodeCount, destinationNodeErr := destinationClient.GetNodeCount(ctx)
	if destinationNodeErr != nil {
		return destinationNodeErr
	}

	destinationLIFs, err := destinationClient.fetchInterClusterLIFs(ctx, destinationCluster, destinationNodeCount)
	if err != nil {
		return err
	}

	// Step3: Generate passphrase in source cluster with destination LIFs
	cp := ontap.ClusterPeer{RemotePeer: ontap.RemotePeer{IPaddresses: destinationLIFs}, Authentication: ontap.Authentication{Passphrase: passphrase}}
	sourceClusterPeerUUID, err := c.createClusterPeer(ctx, cp)
	if err != nil {
		return err
	}

	// Step4: Approve passphrase in destination cluster with source LIFs
	cp = ontap.ClusterPeer{RemotePeer: ontap.RemotePeer{IPaddresses: sourceLIFs}, Authentication: ontap.Authentication{Passphrase: passphrase}}
	if _, err = destinationClient.createClusterPeer(ctx, cp); err != nil {
		if sourceClusterPeerUUID != "" {
			if err2 := c.removeClusterPeer(ctx, sourceClusterPeerUUID); err2 != nil {
				return errors.Join(err, fmt.Errorf("rollback of source cluster peer %s failed, remove it manually: %w", sourceClusterPeerUUID, err2))
			}
		}
		return err
	}
	return nil
}

func (c *Client) fetchInterClusterLIFs(ctx context.Context, cluster string, nodeCount int) ([]string, error) {
	var (
		statusCode int
		icls       []string
		icl        ontap.GetData
	)
	responseHeaders := http.Header{}

	params := url.Values{}
	// Filter inter cluster LIFs which are up and running.
	params.Set("enabled", "true")
	params.Set("state", "up")
	params.Set("fields", "ip.address,location.home_node.name")
	params.Set("services", "intercluster_core")

	builder := c.baseRequestBuilder(`/api/network/ip/interfaces`, &statusCode, responseHeaders).
		Params(params).
		ToJSON(&icl)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return []string{}, err
	}

	if icl.NumRecords == 0 {
		return []string{}, fmt.Errorf("failed to find up and running intercluster LIFS for cluster=%s because it does not exist", cluster)
	}

	var lifHomeNodeNames []string
	for _, lifData := range icl.Records {
		icls = append(icls, lifData.IP.Address)
		if !slices.Contains(lifHomeNodeNames, lifData.Location.HomeNode.Name) {
			lifHomeNodeNames = append(lifHomeNodeNames, lifData.Location.HomeNode.Name)
		}
	}

	if len(lifHomeNodeNames) < nodeCount {
		return []string{}, fmt.Errorf("cluster %s has enabled and up intercluster LIFs on only %d of %d node(s); every node needs at least one enabled and up intercluster LIF, otherwise volumes on that node cannot be replicated", cluster, len(lifHomeNodeNames), nodeCount)
	}

	return icls, nil
}

func (c *Client) createClusterPeer(ctx context.Context, clusterPeer ontap.ClusterPeer) (string, error) {
	var (
		buf        bytes.Buffer
		res        ontap.GetData
		statusCode int
	)
	responseHeaders := http.Header{}
	builder := c.baseRequestBuilder(`/api/cluster/peers`, &statusCode, responseHeaders).
		BodyJSON(clusterPeer).
		ToBytesBuffer(&buf)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return "", err
	}

	if err := c.handleJob(ctx, statusCode, &buf); err != nil {
		return "", err
	}

	if err := json.Unmarshal(buf.Bytes(), &res); err != nil {
		return "", fmt.Errorf("failed to decode cluster peer job response: %w", err)
	}

	if res.NumRecords == 0 {
		return "", errors.New("cluster peer not found")
	}
	if res.NumRecords != 1 {
		return "", fmt.Errorf("found %d cluster peer, expected 1", res.NumRecords)
	}

	clPeerUUID := strings.TrimSpace(res.Records[0].UUID)
	if clPeerUUID == "" {
		return "", errors.New("cluster peer response is missing UUID")
	}

	return clPeerUUID, nil
}

func (c *Client) DeleteClusterPeer(ctx context.Context, destinationClient *Client) error {
	// Step1: fetch source and destination UUID
	sourceClusterName, err := c.fetchClusterName(ctx)
	if err != nil {
		return err
	}
	sourceUUID, err := destinationClient.fetchClusterPeerUUID(ctx, sourceClusterName)
	if err != nil {
		return err
	}
	destinationClusterName, err := destinationClient.fetchClusterName(ctx)
	if err != nil {
		return err
	}
	destinationUUID, err := c.fetchClusterPeerUUID(ctx, destinationClusterName)
	if err != nil {
		return err
	}

	// Step2: delete cluster peer from source cluster
	err1 := c.removeClusterPeer(ctx, destinationUUID)

	// Step3: delete cluster peer from destination cluster
	err2 := destinationClient.removeClusterPeer(ctx, sourceUUID)
	if err1 != nil || err2 != nil {
		return errors.Join(err1, err2)
	}
	return nil
}

func (c *Client) removeClusterPeer(ctx context.Context, cpUUID string) error {
	var (
		statusCode int
		buf        bytes.Buffer
	)
	responseHeaders := http.Header{}
	builder := c.baseRequestBuilder(`/api/cluster/peers/`+url.PathEscape(cpUUID), &statusCode, responseHeaders).
		Delete().
		ToBytesBuffer(&buf)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return err
	}

	return c.handleJob(ctx, statusCode, &buf)
}

func (c *Client) fetchClusterName(ctx context.Context) (string, error) {
	var (
		statusCode int
		cl         ontap.Cluster
	)
	responseHeaders := http.Header{}
	params := url.Values{}
	params.Set("fields", "name")

	builder := c.baseRequestBuilder(`/api/cluster`, &statusCode, responseHeaders).
		Params(params).
		ToJSON(&cl)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return "", err
	}

	return cl.Name, nil
}

func (c *Client) fetchClusterPeerUUID(ctx context.Context, remoteClusterName string) (string, error) {
	var (
		statusCode int
		cp         ontap.GetData
	)
	responseHeaders := http.Header{}
	params := url.Values{}
	params.Set("fields", "uuid")
	params.Set("remote.name", remoteClusterName)

	builder := c.baseRequestBuilder(`/api/cluster/peers`, &statusCode, responseHeaders).
		Params(params).
		ToJSON(&cp)

	if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
		return "", err
	}

	if cp.NumRecords == 0 {
		return "", fmt.Errorf("failed to find cluster peer relationships for remote cluster=%s because it does not exist", remoteClusterName)
	}
	if cp.NumRecords != 1 {
		return "", fmt.Errorf("failed to find cluster peer relationships for remote cluster=%s because there are %d matching records", remoteClusterName, cp.NumRecords)
	}

	return cp.Records[0].UUID, nil
}
