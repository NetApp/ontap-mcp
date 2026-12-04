package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/netapp/ontap-mcp/assert"
)

func TestSnapMirrorContract(t *testing.T) {
	const (
		srcPath  = "srsvm:srvol"
		dstPath  = "dtsvm:dtvol"
		smUUID   = "sm-uuid"
		accepted = `{"job":{"uuid":"job-1"}}`
	)
	// lookup is the destination-path lookup that precedes every update and delete. An empty uuid
	// means the relationship does not exist.
	lookup := func(uuid, policyType string) exchange {
		e := exchange{method: http.MethodGet, path: "/api/snapmirror/relationships?fields=uuid,policy.type&destination.path=" + dstPath,
			resp: `{"num_records":0,"records":[]}`}
		if uuid != "" {
			e.resp = `{"num_records":1,"records":[{"uuid":"` + uuid + `","policy":{"type":"` + policyType + `"}}]}`
		}
		return e
	}
	// patch expects a PATCH of the relationship that ONTAP accepts as job-1.
	patch := func(body string) exchange {
		return exchange{method: http.MethodPatch, path: "/api/snapmirror/relationships/" + smUUID, body: body, status: http.StatusAccepted, resp: accepted}
	}
	jobDone := exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1", resp: `{"uuid":"job-1","state":"success"}`}
	jobFailed := func(msg, code string) exchange {
		return exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1",
			resp: `{"uuid":"job-1","state":"failure","error":{"message":"` + msg + `","code":"` + code + `"}}`}
	}
	found := lookup(smUUID, "async")
	missing := lookup("", "")
	modify := func(operation string, update map[string]any) map[string]any {
		args := map[string]any{"cluster_name": contractCluster, "operation": operation, "destination.path": dstPath}
		if update != nil {
			args["snapmirror_update"] = update
		}
		return args
	}
	createArgs := map[string]any{"destination_cluster_name": contractCluster, "source.path": srcPath, "destination.path": dstPath, "policy_name": "Asynchronous"}
	createBody := `{"source":{"path":"srsvm:srvol"},"destination":{"path":"dtsvm:dtvol"},"policy":{"name":"Asynchronous"}}`
	transferArgs := map[string]any{"cluster_name": contractCluster, "destination.path": dstPath}

	tests := []struct {
		name     string
		tool     string
		args     map[string]any
		ontap    []exchange
		wantText string
		wantErr  bool
	}{
		// Create SnapMirror relationship
		{
			name: "create posts source, destination and policy",
			tool: "create_snapmirror",
			args: createArgs,
			ontap: append(snapMirrorCreatePreflight(), []exchange{
				{method: http.MethodPost, path: "/api/snapmirror/relationships", body: createBody, status: http.StatusAccepted, resp: accepted},
				jobDone,
			}...),
			wantText: "SnapMirror relationship created successfully",
		},
		{
			name: "create surfaces ONTAP error message",
			tool: "create_snapmirror",
			args: createArgs,
			ontap: append(snapMirrorCreatePreflight(), []exchange{
				{method: http.MethodPost, path: "/api/snapmirror/relationships", body: createBody, status: http.StatusBadRequest,
					resp: `{"error":{"message":"Destination volume \"dtvol\" must be of type DP.","code":"13303812"}}`},
			}...),
			wantText: `message: Destination volume "dtvol" must be of type DP. code: 13303812`,
			wantErr:  true,
		},
		{
			name: "create surfaces async job failure",
			tool: "create_snapmirror",
			args: createArgs,
			ontap: append(snapMirrorCreatePreflight(), []exchange{
				{method: http.MethodPost, path: "/api/snapmirror/relationships", body: createBody, status: http.StatusAccepted, resp: accepted},
				jobFailed("Policy Asynchronous not found", "13303825"),
			}...),
			wantText: "job failed code=13303825 msg=Policy Asynchronous not found",
			wantErr:  true,
		},
		{
			name:     "create without source path sends nothing",
			tool:     "create_snapmirror",
			args:     map[string]any{"destination_cluster_name": contractCluster, "source.path": "", "destination.path": dstPath, "policy_name": "Asynchronous"},
			wantText: "source.path is required",
			wantErr:  true,
		},
		{
			name:     "create without destination path sends nothing",
			tool:     "create_snapmirror",
			args:     map[string]any{"destination_cluster_name": contractCluster, "source.path": srcPath, "destination.path": "", "policy_name": "Asynchronous"},
			wantText: "destination.path is required",
			wantErr:  true,
		},
		{
			name:     "create without policy sends nothing",
			tool:     "create_snapmirror",
			args:     map[string]any{"destination_cluster_name": contractCluster, "source.path": srcPath, "destination.path": dstPath, "policy_name": ""},
			wantText: "policy_name is required",
			wantErr:  true,
		},
		{
			name:     "create on unknown cluster sends nothing",
			tool:     "create_snapmirror",
			args:     map[string]any{"destination_cluster_name": "nope", "source.path": srcPath, "destination.path": dstPath, "policy_name": "Asynchronous"},
			wantText: "destination cluster nope not found",
			wantErr:  true,
		},

		// Update SnapMirror relationship (transfer schedule)
		{
			name:     "modify sets transfer schedule by UUID",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"transfer_schedule_name": "hourly"}),
			ontap:    []exchange{found, patch(`{"transfer_schedule":{"name":"hourly"}}`), jobDone},
			wantText: "SnapMirror relationship updated successfully",
		},
		// Update SnapMirror relationship 2 (policy)
		{
			name:     "modify changes policy by UUID",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"policy_name": "MirrorAndVault"}),
			ontap:    []exchange{found, patch(`{"policy":{"name":"MirrorAndVault"}}`), jobDone},
			wantText: "SnapMirror relationship updated successfully",
		},
		{
			name:     "modify of missing relationship stops after lookup",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"policy_name": "MirrorAndVault"}),
			ontap:    []exchange{missing},
			wantText: `SnapMirror relationship with destination "dtsvm:dtvol" not found`,
			wantErr:  true,
		},
		{
			name: "modify refuses ambiguous destination",
			tool: "modify_snapmirror",
			args: modify("update", map[string]any{"policy_name": "MirrorAndVault"}),
			ontap: []exchange{{method: http.MethodGet, path: "/api/snapmirror/relationships?fields=uuid,policy.type&destination.path=" + dstPath,
				resp: `{"num_records":2,"records":[{"uuid":"a"},{"uuid":"b"}]}`}},
			wantText: `found 2 SnapMirror relationships with destination "dtsvm:dtvol", expected 1`,
			wantErr:  true,
		},
		{
			name: "modify surfaces ONTAP error on PATCH",
			tool: "modify_snapmirror",
			args: modify("update", map[string]any{"policy_name": "NoSuchPolicy"}),
			ontap: []exchange{
				found,
				{method: http.MethodPatch, path: "/api/snapmirror/relationships/" + smUUID, body: `{"policy":{"name":"NoSuchPolicy"}}`, status: http.StatusBadRequest,
					resp: `{"error":{"message":"Policy \"NoSuchPolicy\" does not exist.","code":"13303845"}}`},
			},
			wantText: `message: Policy "NoSuchPolicy" does not exist. code: 13303845`,
			wantErr:  true,
		},
		{
			name:     "modify update without fields sends nothing",
			tool:     "modify_snapmirror",
			args:     modify("update", nil),
			wantText: "at least one updatable field must be provided",
			wantErr:  true,
		},
		{
			name:     "modify without destination path sends nothing",
			tool:     "modify_snapmirror",
			args:     map[string]any{"cluster_name": contractCluster, "operation": "update", "destination.path": "", "snapmirror_update": map[string]any{"policy_name": "MirrorAndVault"}},
			wantText: "destination.path is required",
			wantErr:  true,
		},
		{
			name:     "modify rejects unknown operation",
			tool:     "modify_snapmirror",
			args:     modify("create", nil),
			wantText: `unsupported operation "create"; supported values: update, delete`,
			wantErr:  true,
		},
		{
			name:     "modify rejects unknown snapmirror_operation",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "abort", "policy_name": "MirrorAndVault"}),
			wantText: `unsupported snapmirror_operation "abort"; supported values: initialize, break, resync, pause, quiesce, resume`,
			wantErr:  true,
		},

		// Initialize SnapMirror relationship
		{
			name:     "initialize patches state snapmirrored",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "initialize"}),
			ontap:    []exchange{found, patch(`{"state":"snapmirrored"}`), jobDone},
			wantText: "SnapMirror relationship initialized successfully",
		},
		{
			name:     "initialize of sync relationship patches state in_sync",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "initialize"}),
			ontap:    []exchange{lookup(smUUID, "sync"), patch(`{"state":"in_sync"}`), jobDone},
			wantText: "SnapMirror relationship initialized successfully",
		},
		{
			name:     "initialize surfaces async job failure",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "initialize"}),
			ontap:    []exchange{found, patch(`{"state":"snapmirrored"}`), jobFailed("Transfer failed: source volume is offline", "13303890")},
			wantText: "job failed code=13303890 msg=Transfer failed: source volume is offline",
			wantErr:  true,
		},
		{
			name:     "initialize of missing relationship stops after lookup",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "initialize"}),
			ontap:    []exchange{missing},
			wantText: `SnapMirror relationship with destination "dtsvm:dtvol" not found`,
			wantErr:  true,
		},

		// Break SnapMirror relationship
		{
			name:     "break patches state broken_off",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "break"}),
			ontap:    []exchange{found, patch(`{"state":"broken_off"}`), jobDone},
			wantText: "SnapMirror relationship broken successfully",
		},
		{
			name:     "break of sync relationship still patches broken_off",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "break"}),
			ontap:    []exchange{lookup(smUUID, "sync"), patch(`{"state":"broken_off"}`), jobDone},
			wantText: "SnapMirror relationship broken successfully",
		},

		// Resync SnapMirror relationship
		{
			name:     "resync patches state snapmirrored",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "resync"}),
			ontap:    []exchange{found, patch(`{"state":"snapmirrored"}`), jobDone},
			wantText: "SnapMirror relationship resynced successfully",
		},

		// Pause SnapMirror relationship
		{
			name:     "pause patches state paused",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "pause"}),
			ontap:    []exchange{found, patch(`{"state":"paused"}`), jobDone},
			wantText: "SnapMirror relationship paused successfully",
		},
		{
			name:     "quiesce is an alias for pause",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "quiesce"}),
			ontap:    []exchange{found, patch(`{"state":"paused"}`), jobDone},
			wantText: "SnapMirror relationship paused successfully",
		},
		{
			name: "pause surfaces ONTAP error on PATCH",
			tool: "modify_snapmirror",
			args: modify("update", map[string]any{"snapmirror_operation": "pause"}),
			ontap: []exchange{
				found,
				{method: http.MethodPatch, path: "/api/snapmirror/relationships/" + smUUID, body: `{"state":"paused"}`, status: http.StatusBadRequest,
					resp: `{"error":{"message":"Invalid state transition from uninitialized to paused.","code":"13303808"}}`},
			},
			wantText: "message: Invalid state transition from uninitialized to paused. code: 13303808",
			wantErr:  true,
		},

		// Resume SnapMirror relationship
		{
			name:     "resume patches state snapmirrored",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "resume"}),
			ontap:    []exchange{found, patch(`{"state":"snapmirrored"}`), jobDone},
			wantText: "SnapMirror relationship resumed successfully",
		},
		{
			name:     "resume of sync relationship patches state in_sync",
			tool:     "modify_snapmirror",
			args:     modify("update", map[string]any{"snapmirror_operation": "resume"}),
			ontap:    []exchange{lookup(smUUID, "sync"), patch(`{"state":"in_sync"}`), jobDone},
			wantText: "SnapMirror relationship resumed successfully",
		},

		// Delete SnapMirror relationship
		{
			name: "delete removes relationship by UUID",
			tool: "modify_snapmirror",
			args: modify("delete", nil),
			ontap: []exchange{
				found,
				{method: http.MethodDelete, path: "/api/snapmirror/relationships/" + smUUID, status: http.StatusAccepted, resp: accepted},
				jobDone,
			},
			wantText: "SnapMirror relationship deleted successfully",
		},
		{
			name:     "delete of missing relationship stops after lookup",
			tool:     "modify_snapmirror",
			args:     modify("delete", nil),
			ontap:    []exchange{missing},
			wantText: `SnapMirror relationship with destination "dtsvm:dtvol" not found`,
			wantErr:  true,
		},
		{
			name: "delete surfaces async job failure",
			tool: "modify_snapmirror",
			args: modify("delete", nil),
			ontap: []exchange{
				found,
				{method: http.MethodDelete, path: "/api/snapmirror/relationships/" + smUUID, status: http.StatusAccepted, resp: accepted},
				jobFailed("Relationship is busy with a transfer.", "13303869"),
			},
			wantText: "job failed code=13303869 msg=Relationship is busy with a transfer.",
			wantErr:  true,
		},
		{
			name: "delete surfaces ONTAP error",
			tool: "modify_snapmirror",
			args: modify("delete", nil),
			ontap: []exchange{
				found,
				{method: http.MethodDelete, path: "/api/snapmirror/relationships/" + smUUID, status: http.StatusForbidden,
					resp: `{"error":{"message":"not authorized for that command","code":"6"}}`},
			},
			wantText: "message: not authorized for that command code: 6",
			wantErr:  true,
		},

		// Transfer tools: not in the integration test, but they share the lookup.
		{
			name: "update transfer starts a transfer",
			tool: "update_snapmirror_transfer",
			args: transferArgs,
			ontap: []exchange{
				found,
				{method: http.MethodPost, path: "/api/snapmirror/relationships/" + smUUID + "/transfers", body: `{}`, status: http.StatusCreated, resp: `{}`},
			},
			wantText: "SnapMirror transfer updated successfully",
		},
		{
			name:     "update transfer of missing relationship stops after lookup",
			tool:     "update_snapmirror_transfer",
			args:     transferArgs,
			ontap:    []exchange{missing},
			wantText: `SnapMirror relationship with destination "dtsvm:dtvol" not found`,
			wantErr:  true,
		},
		{
			name: "abort transfer aborts the active transfer",
			tool: "abort_snapmirror_transfer",
			args: transferArgs,
			ontap: []exchange{
				found,
				{method: http.MethodGet, path: "/api/snapmirror/relationships/" + smUUID + "/transfers?fields=uuid&state=transferring",
					resp: `{"num_records":1,"records":[{"uuid":"xfer-1"}]}`},
				{method: http.MethodPatch, path: "/api/snapmirror/relationships/" + smUUID + "/transfers/xfer-1", body: `{"state":"aborted"}`, status: http.StatusAccepted, resp: accepted},
				jobDone,
			},
			wantText: "SnapMirror transfer aborted successfully",
		},
		{
			name: "abort transfer aborts every active transfer",
			tool: "abort_snapmirror_transfer",
			args: transferArgs,
			ontap: []exchange{
				found,
				{method: http.MethodGet, path: "/api/snapmirror/relationships/" + smUUID + "/transfers?fields=uuid&state=transferring",
					resp: `{"num_records":2,"records":[{"uuid":"xfer-1"},{"uuid":"xfer-2"}]}`},
				{method: http.MethodPatch, path: "/api/snapmirror/relationships/" + smUUID + "/transfers/xfer-1", body: `{"state":"aborted"}`, status: http.StatusAccepted, resp: accepted},
				jobDone,
				{method: http.MethodPatch, path: "/api/snapmirror/relationships/" + smUUID + "/transfers/xfer-2", body: `{"state":"aborted"}`, status: http.StatusAccepted, resp: `{"job":{"uuid":"job-2"}}`},
				{method: http.MethodGet, path: "/api/cluster/jobs/job-2", resp: `{"uuid":"job-2","state":"success"}`},
			},
			wantText: "SnapMirror transfer aborted successfully",
		},
		{
			name: "abort transfer with nothing transferring",
			tool: "abort_snapmirror_transfer",
			args: transferArgs,
			ontap: []exchange{
				found,
				{method: http.MethodGet, path: "/api/snapmirror/relationships/" + smUUID + "/transfers?fields=uuid&state=transferring",
					resp: `{"num_records":0,"records":[]}`},
			},
			wantText: "SnapMirror transfer with state transferring not found",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cs := newContractSession(t, "multiplex", tt.ontap)
			text, isErr := callTool(t, cs, tt.tool, tt.args)
			assert.Equal(t, isErr, tt.wantErr)
			// assert.Contains is not on main yet, so check the substring here.
			if !strings.Contains(text, tt.wantText) {
				t.Errorf("tool output %q does not contain %q", text, tt.wantText)
			}
		})
	}
}

func snapMirrorCreatePreflight(relationshipResponse ...string) []exchange {
	const (
		clusterName = "/api/cluster?fields=*"
		svmFields   = "fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.cluster.name=contract-cluster&peer.svm.name="
		volFields   = "fields=uuid%2Cname%2Csvm.name%2Ctype%2Cstate%2Csize%2Cnas.path&max_records=2&name="
	)
	relationshipResult := `{"records":[],"num_records":0}`
	if len(relationshipResponse) > 0 {
		relationshipResult = relationshipResponse[0]
	}
	return []exchange{
		{method: http.MethodGet, path: clusterName, resp: `{"name":"contract-cluster","version":{"generation":9,"major":9,"minor":15}}`},
		{method: http.MethodGet, path: "/api/svm/peers?" + svmFields + "dtsvm&svm.name=srsvm", resp: `{"records":[{"uuid":"src-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/svm/peers?" + svmFields + "srsvm&svm.name=dtsvm", resp: `{"records":[{"uuid":"dst-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=srsvm", resp: `{"records":[{"name":"srsvm"}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=dtsvm", resp: `{"records":[{"name":"dtsvm"}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/storage/volumes?" + volFields + "srvol&svm.name=srsvm", resp: `{"records":[{"uuid":"src-vol","name":"srvol","type":"rw","state":"online","size":100,"svm":{"name":"srsvm"}}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/storage/volumes?" + volFields + "dtvol&svm.name=dtsvm", resp: `{"records":[{"uuid":"dst-vol","name":"dtvol","type":"dp","state":"online","size":100,"svm":{"name":"dtsvm"}}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/snapmirror/relationships?destination.path=dtsvm%3Adtvol&fields=uuid%2Cstate%2Csource.path%2Csource.cluster.name%2Cdestination.path%2Cpolicy.name&max_records=2", resp: relationshipResult},
		{method: http.MethodGet, path: "/api/snapmirror/policies?fields=name%2Ctype&max_records=2&name=Asynchronous", resp: `{"records":[{"name":"Asynchronous","type":"async"}],"num_records":1}`},
	}
}

func TestCreateSnapMirrorRemoteClusterPreflight(t *testing.T) {
	cs := newMultiClusterSession(t, "multiplex", remoteSnapMirrorScripts(true, true, true, true))
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": "destination",
		"source_cluster_name":      "source",
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Asynchronous",
	})
	assert.False(t, isErr)
	assert.Contains(t, text, "SnapMirror relationship created successfully")
}

func TestCreateSnapMirrorBlocksWhenClusterPeerIsMissing(t *testing.T) {
	cs := newMultiClusterSession(t, "multiplex", remoteSnapMirrorScripts(false, true, true, true))
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": "destination",
		"source_cluster_name":      "source",
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Asynchronous",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, "SnapMirror preflight failed")
	assert.Contains(t, text, "no cluster peer relationship")
}

func TestCreateSnapMirrorBlocksWhenSVMPeerIsMissing(t *testing.T) {
	cs := newMultiClusterSession(t, "multiplex", remoteSnapMirrorScripts(true, true, false, true))
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": "destination",
		"source_cluster_name":      "source",
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Asynchronous",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, "SnapMirror preflight failed")
	assert.Contains(t, text, "no SVM peer relationship")
}

func TestCreateSnapMirrorReusesMatchingRelationship(t *testing.T) {
	relationship := `{"records":[{"uuid":"relationship-1","state":"snapmirrored","source":{"path":"srsvm:srvol"},"destination":{"path":"dtsvm:dtvol"},"policy":{"name":"Asynchronous"}}],"num_records":1}`
	cs := newMultiClusterSession(t, "multiplex", map[string][]exchange{
		contractCluster: snapMirrorCreatePreflight(relationship),
	})
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": contractCluster,
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Asynchronous",
	})
	assert.False(t, isErr)
	assert.Contains(t, text, "matching SnapMirror relationship already exists")
}

func remoteSnapMirrorScripts(sourcePeerAvailable, destinationPeerAvailable, sourceSVMPeerAvailable, destinationSVMPeerAvailable bool) map[string][]exchange {
	const lifFields = "fields=name%2Cenabled%2Cstate%2Cip.address%2Clocation.home_node.name&max_records=500&services=intercluster_core"
	const clusterPeerFields = "fields=name%2Cuuid%2Cstatus&max_records=500&remote.name="
	const svmPeerFields = "fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.cluster.name="
	const volumeFields = "fields=uuid%2Cname%2Csvm.name%2Ctype%2Cstate%2Csize%2Cnas.path&max_records=2&name="
	lifs := exchange{method: http.MethodGet, path: "/api/network/ip/interfaces?" + lifFields,
		resp: `{"records":[{"name":"icl1","enabled":true,"state":"up","location":{"home_node":{"name":"node1"}}}],"num_records":1}`}
	nodeCount := exchange{method: http.MethodGet, path: "/api/cluster/nodes?max_records=500", resp: `{"num_records":1}`}
	sourceCluster := exchange{method: http.MethodGet, path: "/api/cluster?fields=*",
		resp: `{"name":"source-ontap","version":{"generation":9,"major":16,"minor":1}}`}
	destinationCluster := exchange{method: http.MethodGet, path: "/api/cluster?fields=*",
		resp: `{"name":"destination-ontap","version":{"generation":9,"major":15,"minor":1}}`}
	sourcePeer := exchange{method: http.MethodGet, path: "/api/cluster/peers?" + clusterPeerFields + "destination-ontap",
		resp: `{"records":[{"name":"destination-ontap","uuid":"peer-1","status":{"state":"available"}}],"num_records":1}`}
	destinationPeer := exchange{method: http.MethodGet, path: "/api/cluster/peers?" + clusterPeerFields + "source-ontap",
		resp: `{"records":[{"name":"source-ontap","uuid":"peer-2","status":{"state":"available"}}],"num_records":1}`}
	sourceSVMPeer := exchange{method: http.MethodGet, path: "/api/svm/peers?" + svmPeerFields + "destination-ontap&peer.svm.name=dtsvm&svm.name=srsvm",
		resp: `{"records":[{"uuid":"src-svm-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`}
	destinationSVMPeer := exchange{method: http.MethodGet, path: "/api/svm/peers?" + svmPeerFields + "source-ontap&peer.svm.name=srsvm&svm.name=dtsvm",
		resp: `{"records":[{"uuid":"dst-svm-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`}
	sourceSVM := exchange{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=srsvm",
		resp: `{"records":[{"name":"srsvm"}],"num_records":1}`}
	destinationSVM := exchange{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=dtsvm",
		resp: `{"records":[{"name":"dtsvm"}],"num_records":1}`}
	if !sourcePeerAvailable {
		sourcePeer.resp = `{"records":[],"num_records":0}`
	}
	if !destinationPeerAvailable {
		destinationPeer.resp = `{"records":[],"num_records":0}`
	}
	if !sourceSVMPeerAvailable {
		sourceSVMPeer.resp = `{"records":[],"num_records":0}`
	}
	if !destinationSVMPeerAvailable {
		destinationSVMPeer.resp = `{"records":[],"num_records":0}`
	}
	sourceVolume := exchange{method: http.MethodGet,
		path: "/api/storage/volumes?" + volumeFields + "srvol&svm.name=srsvm",
		resp: `{"records":[{"uuid":"src-vol","name":"srvol","type":"rw","state":"online","size":100,"svm":{"name":"srsvm"}}],"num_records":1}`,
	}
	destinationVolume := exchange{method: http.MethodGet,
		path: "/api/storage/volumes?" + volumeFields + "dtvol&svm.name=dtsvm",
		resp: `{"records":[{"uuid":"dst-vol","name":"dtvol","type":"dp","state":"online","size":100,"svm":{"name":"dtsvm"}}],"num_records":1}`,
	}
	relationships := exchange{method: http.MethodGet,
		path: "/api/snapmirror/relationships?destination.path=dtsvm%3Adtvol&fields=uuid%2Cstate%2Csource.path%2Csource.cluster.name%2Cdestination.path%2Cpolicy.name&max_records=2",
		resp: `{"records":[],"num_records":0}`,
	}
	policy := exchange{method: http.MethodGet,
		path: "/api/snapmirror/policies?fields=name%2Ctype&max_records=2&name=Asynchronous",
		resp: `{"records":[{"name":"Asynchronous","type":"async"}],"num_records":1}`,
	}
	const createBody = `{"source":{"path":"srsvm:srvol","cluster":{"name":"source-ontap"}},"destination":{"path":"dtsvm:dtvol"},"policy":{"name":"Asynchronous"}}`
	destinationExchanges := []exchange{
		lifs,
		nodeCount,
		destinationCluster,
		destinationPeer,
		destinationSVMPeer,
		destinationSVM,
		destinationVolume,
		relationships,
		policy,
	}
	if sourcePeerAvailable && destinationPeerAvailable && sourceSVMPeerAvailable && destinationSVMPeerAvailable {
		destinationExchanges = append(destinationExchanges,
			exchange{method: http.MethodPost, path: "/api/snapmirror/relationships", body: createBody, status: http.StatusAccepted, resp: `{"job":{"uuid":"job-1"}}`},
			exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1", resp: `{"uuid":"job-1","state":"success"}`},
		)
	}
	return map[string][]exchange{
		"source": {
			lifs,
			nodeCount,
			sourceCluster,
			sourcePeer,
			sourceSVMPeer,
			sourceSVM,
			sourceVolume,
		},
		"destination": destinationExchanges,
	}
}
