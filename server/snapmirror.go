package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/netapp/ontap-mcp/ontap"
	"github.com/netapp/ontap-mcp/rest"
	"github.com/netapp/ontap-mcp/tool"
)

func (a *App) CreateSnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirrorCreate) (*mcp.CallToolResult, any, error) {
	rel, err := newCreateSnapMirror(parameters)
	if err != nil {
		return nil, nil, err
	}

	destinationCluster := strings.TrimSpace(parameters.DestinationCluster)
	destinationCanonical, ok := a.resolveCluster(destinationCluster)
	if !ok {
		err := fmt.Errorf("destination cluster %s not found", destinationCluster)
		return errorResult(err), nil, err
	}
	sourceCluster := strings.TrimSpace(parameters.SourceCluster)
	if sourceCluster == "" {
		sourceCluster = destinationCluster
	}
	sourceCanonical, ok := a.resolveCluster(sourceCluster)
	if !ok {
		err := fmt.Errorf("source cluster %s not found", sourceCluster)
		return errorResult(err), nil, err
	}

	unlock, busy := a.lockReplicationClusters(sourceCanonical, destinationCanonical)
	if busy != nil {
		return errorResult(busy), nil, nil
	}
	defer unlock()

	sourceClient, err := a.getClient(sourceCanonical)
	if err != nil {
		return errorResult(err), nil, err
	}
	destinationClient, err := a.getClient(destinationCanonical)
	if err != nil {
		return errorResult(err), nil, err
	}
	preflightParams := tool.ValidateReplicationParams{
		SourceCluster:      sourceCanonical,
		DestinationCluster: destinationCanonical,
		SourcePath:         parameters.SourcePath,
		DestinationPath:    parameters.DestinationPath,
		PolicyName:         parameters.PolicyName,
	}
	preflightArgs, err := newValidateReplication(preflightParams)
	if err != nil {
		return errorResult(err), nil, err
	}
	// Without source_cluster_name the source is assumed to be local. A source SVM found only
	// through the destination SVM's peer is looked up the same way validate_replication does.
	if strings.TrimSpace(parameters.SourceCluster) == "" {
		lookup, err := a.lookUpOmittedSource(ctx, destinationClient, destinationCanonical, preflightArgs)
		if err != nil {
			return errorResult(err), nil, err
		}
		if lookup.registered != "" {
			if !a.locks.TryRLock(lookup.registered) {
				return errorResult(fmt.Errorf("another write operation is in progress on source cluster %s, please try again", lookup.registered)), nil, nil
			}
			defer a.locks.RUnlock(lookup.registered)
			sourceCanonical = lookup.registered
			if sourceClient, err = a.getClient(sourceCanonical); err != nil {
				return errorResult(err), nil, err
			}
		}
		if preflightArgs, err = withSourceLookup(preflightArgs, lookup, preflightParams); err != nil {
			return errorResult(err), nil, err
		}
	}
	sourceSVM := preflightArgs.sourceSVM
	preflight := a.checkReplication(ctx, preflightArgs, sourceCanonical, destinationCanonical, sourceClient, destinationClient)
	if !preflight.response.CanReplicate {
		return preflightFailedResult(preflight.response), nil, nil
	}
	rel.Source.Path = preflightArgs.sourcePath
	rel.Destination.Path = preflightArgs.destinationPath
	if preflight.existing != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "A matching SnapMirror relationship already exists, so no new relationship was created; " + existingRelationshipStatus(*preflight.existing)},
			},
		}, preflight.response, nil
	}
	if sourceCanonical != destinationCanonical {
		rel.Source.Cluster = ontap.NameAndUUID{Name: preflight.sourceClusterName}
	}

	if err := destinationClient.CreateSnapMirror(ctx, rel); err != nil {
		return errorResult(err), nil, err
	}

	text := "SnapMirror relationship created successfully"
	if preflightArgs.unregisteredSourceCluster != "" {
		text += fmt.Sprintf(". The source SVM %s is on cluster %s, which is not registered, so only destination-side checks ran before the create",
			sourceSVM, preflightArgs.unregisteredSourceCluster)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: text},
		},
	}, preflight.response, nil
}

func (a *App) UpdateSnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirror) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	rel, err := newUpdateSnapMirror(parameters)
	if err != nil {
		return nil, nil, err
	}
	return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship updated successfully")
}

func (a *App) DeleteSnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirror) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	if err := validateDestination(parameters.DestinationPath); err != nil {
		return nil, nil, err
	}

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	if err := client.DeleteSnapMirror(ctx, parameters.DestinationPath); err != nil {
		return errorResult(err), nil, err
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "SnapMirror relationship deleted successfully"},
		},
	}, nil, nil
}

func (a *App) ModifySnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirrorModify) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	if err := validateDestination(parameters.DestinationPath); err != nil {
		return nil, nil, err
	}

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	switch parameters.Operation {
	case "update":
		switch parameters.SnapMirrorUpdate.SnapMirrorOperation {
		case "initialize":
			rel, err := newUpdateSnapMirror(tool.SnapMirror{
				DestinationPath:      parameters.DestinationPath,
				PolicyName:           parameters.SnapMirrorUpdate.PolicyName,
				TransferScheduleName: parameters.SnapMirrorUpdate.TransferScheduleName,
				State:                "snapmirrored",
			})
			if err != nil {
				return nil, nil, err
			}
			return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship initialized successfully")
		case "break":
			rel, err := newUpdateSnapMirror(tool.SnapMirror{
				DestinationPath:      parameters.DestinationPath,
				PolicyName:           parameters.SnapMirrorUpdate.PolicyName,
				TransferScheduleName: parameters.SnapMirrorUpdate.TransferScheduleName,
				State:                "broken_off",
			})
			if err != nil {
				return nil, nil, err
			}
			return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship broken successfully")
		case "resync":
			rel, err := newUpdateSnapMirror(tool.SnapMirror{
				DestinationPath:      parameters.DestinationPath,
				PolicyName:           parameters.SnapMirrorUpdate.PolicyName,
				TransferScheduleName: parameters.SnapMirrorUpdate.TransferScheduleName,
				State:                "snapmirrored",
			})
			if err != nil {
				return nil, nil, err
			}
			return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship resynced successfully")
		case "pause", "quiesce":
			rel, err := newUpdateSnapMirror(tool.SnapMirror{
				DestinationPath:      parameters.DestinationPath,
				PolicyName:           parameters.SnapMirrorUpdate.PolicyName,
				TransferScheduleName: parameters.SnapMirrorUpdate.TransferScheduleName,
				State:                "paused",
			})
			if err != nil {
				return nil, nil, err
			}
			return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship paused successfully")
		case "resume":
			rel, err := newUpdateSnapMirror(tool.SnapMirror{
				DestinationPath:      parameters.DestinationPath,
				PolicyName:           parameters.SnapMirrorUpdate.PolicyName,
				TransferScheduleName: parameters.SnapMirrorUpdate.TransferScheduleName,
				State:                "snapmirrored",
			})
			if err != nil {
				return nil, nil, err
			}
			return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship resumed successfully")
		case "":
			rel, err := newUpdateSnapMirror(tool.SnapMirror{
				DestinationPath:      parameters.DestinationPath,
				PolicyName:           parameters.SnapMirrorUpdate.PolicyName,
				TransferScheduleName: parameters.SnapMirrorUpdate.TransferScheduleName,
				State:                parameters.SnapMirrorUpdate.State,
			})
			if err != nil {
				return nil, nil, err
			}
			return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship updated successfully")
		default:
			return errorResult(fmt.Errorf("unsupported snapmirror_operation %q; supported values: initialize, break, resync, pause, quiesce, resume", parameters.SnapMirrorUpdate.SnapMirrorOperation)), nil, nil
		}
	case "delete":
		err = client.DeleteSnapMirror(ctx, parameters.DestinationPath)
		if err != nil {
			return errorResult(err), nil, err
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "SnapMirror relationship deleted successfully"}}}, nil, nil
	default:
		return errorResult(fmt.Errorf("unsupported operation %q; supported values: update, delete", parameters.Operation)), nil, nil
	}
}

func (a *App) InitializeSnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirror) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	if err := validateDestination(parameters.DestinationPath); err != nil {
		return nil, nil, err
	}

	rel := ontap.SnapMirrorRelationship{State: "snapmirrored"}
	return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship initialized successfully")
}

func (a *App) UpdateSnapMirrorTransfer(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirror) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	if err := validateDestination(parameters.DestinationPath); err != nil {
		return nil, nil, err
	}

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	if err := client.UpdateSnapMirrorTransfer(ctx, parameters.DestinationPath); err != nil {
		return errorResult(err), nil, err
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "SnapMirror transfer updated successfully"},
		},
	}, nil, nil
}

func (a *App) AbortSnapMirrorTransfer(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirror) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	if err := validateDestination(parameters.DestinationPath); err != nil {
		return nil, nil, err
	}

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	rel := ontap.SnapMirrorTransfer{State: "aborted"}
	if err := client.AbortSnapMirrorTransfer(ctx, parameters.DestinationPath, rel); err != nil {
		return errorResult(err), nil, err
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "SnapMirror transfer aborted successfully"},
		},
	}, nil, nil
}

func (a *App) BreakSnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirror) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	if err := validateDestination(parameters.DestinationPath); err != nil {
		return nil, nil, err
	}

	rel := ontap.SnapMirrorRelationship{State: "broken_off"}
	return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship broken successfully")
}

func (a *App) ResyncSnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirror) (*mcp.CallToolResult, any, error) {
	if !a.locks.TryLock(parameters.Cluster) {
		return errorResult(fmt.Errorf("another write operation is in progress on cluster %s, please try again", parameters.Cluster)), nil, nil
	}
	defer a.locks.Unlock(parameters.Cluster)

	client, err := a.getClient(parameters.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	if err := validateDestination(parameters.DestinationPath); err != nil {
		return nil, nil, err
	}

	rel := ontap.SnapMirrorRelationship{State: "snapmirrored"}
	return a.updateSnapMirror(ctx, client, parameters.DestinationPath, rel, "SnapMirror relationship resynced successfully")
}

// lockReplicationClusters takes a read lock on the source, so it is not changed during the
// preflight, and the write lock on the destination. Locks are taken in sorted cluster order, like
// ValidateReplication, so two creates in opposite directions cannot each hold the lock the other
// needs; neither waits, and a busy cluster returns an error that names it.
func (a *App) lockReplicationClusters(source, destination string) (func(), error) {
	type clusterLock struct {
		cluster, role string
		write         bool
	}
	locks := []clusterLock{{cluster: destination, role: "destination", write: true}}
	if source != destination {
		locks = append(locks, clusterLock{cluster: source, role: "source"})
	}
	sort.Slice(locks, func(i, j int) bool { return locks[i].cluster < locks[j].cluster })

	var held []clusterLock
	unlock := func() {
		for _, l := range slices.Backward(held) {
			if l.write {
				a.locks.Unlock(l.cluster)
			} else {
				a.locks.RUnlock(l.cluster)
			}
		}
	}
	for _, l := range locks {
		var ok bool
		if l.write {
			ok = a.locks.TryLock(l.cluster)
		} else {
			ok = a.locks.TryRLock(l.cluster)
		}
		if !ok {
			unlock()
			return nil, fmt.Errorf("another write operation is in progress on %s cluster %s, please try again", l.role, l.cluster)
		}
		held = append(held, l)
	}
	return unlock, nil
}

// preflightFailedResult reports a failed preflight. go-sdk drops structured output from error
// results, so the checks are included in the text as JSON.
func preflightFailedResult(response ValidateReplicationResponse) *mcp.CallToolResult {
	text := "SnapMirror preflight failed: " + response.Message
	if result, err := json.Marshal(response); err == nil {
		text += "\nPreflight result: " + string(result)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: true,
	}
}

func newCreateSnapMirror(in tool.SnapMirrorCreate) (ontap.SnapMirrorRelationship, error) {
	sourcePath := strings.TrimSpace(in.SourcePath)
	destinationPath := strings.TrimSpace(in.DestinationPath)
	policyName := strings.TrimSpace(in.PolicyName)
	if sourcePath == "" {
		return ontap.SnapMirrorRelationship{}, errors.New("source.path is required")
	}
	if destinationPath == "" {
		return ontap.SnapMirrorRelationship{}, errors.New("destination.path is required")
	}
	if policyName == "" {
		return ontap.SnapMirrorRelationship{}, errors.New("policy_name is required")
	}

	return ontap.SnapMirrorRelationship{
		Source:      ontap.SnapMirrorEndpoint{Path: sourcePath},
		Destination: ontap.SnapMirrorEndpoint{Path: destinationPath},
		Policy:      ontap.NameAndUUID{Name: policyName},
	}, nil
}

func newUpdateSnapMirror(in tool.SnapMirror) (ontap.SnapMirrorRelationship, error) {
	out := ontap.SnapMirrorRelationship{}
	if err := validateDestination(in.DestinationPath); err != nil {
		return out, err
	}

	hasUpdate := false
	if in.PolicyName != "" {
		out.Policy = ontap.NameAndUUID{Name: in.PolicyName}
		hasUpdate = true
	}
	if in.TransferScheduleName != "" {
		out.TransferSchedule = ontap.NameAndUUID{Name: in.TransferScheduleName}
		hasUpdate = true
	}
	if in.State != "" {
		out.State = in.State
		hasUpdate = true
	}
	if !hasUpdate {
		return out, errors.New("at least one updatable field must be provided: policy_name, transfer_schedule.name or state")
	}
	return out, nil
}

func validateDestination(destPath string) error {
	if destPath == "" {
		return errors.New("destination.path is required")
	}
	return nil
}

func (a *App) updateSnapMirror(ctx context.Context, client *rest.Client, destPath string, rel ontap.SnapMirrorRelationship, returnText string) (*mcp.CallToolResult, any, error) { //nolint:unparam
	uuid, rType, err := client.GetSnapMirrorUUIDAndType(ctx, destPath)
	if err != nil {
		return errorResult(err), nil, err
	}

	if rel.State == "snapmirrored" && rType == "sync" {
		rel.State = "in_sync"
	}

	if err := client.UpdateSnapMirror(ctx, uuid, rel); err != nil {
		return errorResult(err), nil, err
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: returnText},
		},
	}, nil, nil
}
