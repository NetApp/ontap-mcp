package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/netapp/ontap-mcp/ontap"
	"github.com/netapp/ontap-mcp/rest"
	"github.com/netapp/ontap-mcp/tool"
)

func (a *App) CreateSnapMirror(ctx context.Context, _ *mcp.CallToolRequest, parameters tool.SnapMirrorCreate) (*mcp.CallToolResult, any, error) {
	rel, err := newCreateSnapMirror(parameters, "")
	if err != nil {
		return nil, nil, err
	}

	destinationCanonical, ok := a.resolveCluster(parameters.DestinationCluster)
	if !ok {
		err := fmt.Errorf("destination cluster %s not found", parameters.DestinationCluster)
		return errorResult(err), nil, err
	}
	sourceCluster := strings.TrimSpace(parameters.SourceCluster)
	if sourceCluster == "" {
		sourceCluster = parameters.DestinationCluster
	}
	sourceCanonical, ok := a.resolveCluster(sourceCluster)
	if !ok {
		err := fmt.Errorf("source cluster %s not found", sourceCluster)
		return errorResult(err), nil, err
	}

	if sourceCanonical != destinationCanonical {
		a.locks.RLock(sourceCanonical)
		defer a.locks.RUnlock(sourceCanonical)
	}
	if !a.locks.TryLock(destinationCanonical) {
		return errorResult(fmt.Errorf("another write operation is in progress on destination cluster %s, please try again", parameters.DestinationCluster)), nil, nil
	}
	defer a.locks.Unlock(destinationCanonical)

	sourceClient, err := a.getClient(sourceCanonical)
	if err != nil {
		return errorResult(err), nil, err
	}
	destinationClient, err := a.getClient(destinationCanonical)
	if err != nil {
		return errorResult(err), nil, err
	}
	sourceSVM, _, err := parseReplicationPath(parameters.SourcePath, "source.path")
	if err != nil {
		return errorResult(err), nil, err
	}
	destinationSVM, _, err := parseReplicationPath(parameters.DestinationPath, "destination.path")
	if err != nil {
		return errorResult(err), nil, err
	}
	preflightArgs, err := newValidateReplication(tool.ValidateReplicationParams{
		SourceCluster:      sourceCanonical,
		DestinationCluster: destinationCanonical,
		SourcePath:         parameters.SourcePath,
		DestinationPath:    parameters.DestinationPath,
		PolicyName:         parameters.PolicyName,
	})
	if err != nil {
		return errorResult(err), nil, err
	}
	preflightArgs.sourceSVM = sourceSVM
	preflightArgs.destinationSVM = destinationSVM
	preflightArgs.checkSVMPeer = sourceCanonical != destinationCanonical ||
		!strings.EqualFold(sourceSVM, destinationSVM)
	preflight := a.checkReplication(ctx, preflightArgs, sourceCanonical, destinationCanonical, sourceClient, destinationClient)
	if !preflight.response.CanReplicate {
		message := fmt.Errorf("SnapMirror preflight failed: %s", preflight.response.Message)
		return errorResult(message), preflight.response, nil
	}
	if preflight.existing != nil {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "A matching SnapMirror relationship already exists"},
			},
		}, preflight.response, nil
	}
	if sourceCanonical != destinationCanonical {
		rel.Source.Cluster = ontap.NameAndUUID{Name: preflight.sourceClusterName}
	}

	if err := destinationClient.CreateSnapMirror(ctx, rel); err != nil {
		return errorResult(err), nil, err
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: "SnapMirror relationship created successfully"},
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

func newCreateSnapMirror(in tool.SnapMirrorCreate, sourceClusterName string) (ontap.SnapMirrorRelationship, error) {
	if in.SourcePath == "" {
		return ontap.SnapMirrorRelationship{}, errors.New("source.path is required")
	}
	if in.DestinationPath == "" {
		return ontap.SnapMirrorRelationship{}, errors.New("destination.path is required")
	}
	if in.PolicyName == "" {
		return ontap.SnapMirrorRelationship{}, errors.New("policy_name is required")
	}

	source := ontap.SnapMirrorEndpoint{Path: in.SourcePath}
	if sourceClusterName != "" {
		source.Cluster = ontap.NameAndUUID{Name: sourceClusterName}
	}
	return ontap.SnapMirrorRelationship{
		Source:      source,
		Destination: ontap.SnapMirrorEndpoint{Path: in.DestinationPath},
		Policy:      ontap.NameAndUUID{Name: in.PolicyName},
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
