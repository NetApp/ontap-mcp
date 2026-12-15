package server

import (
	"net/http"
	"net/url"
	"slices"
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
		volFields   = "fields=uuid%2Cname%2Csvm.name%2Ctype%2Cstate%2Csize%2Cautosize.mode%2Cnas.path&max_records=2&name="
	)
	relationshipResult := `{"records":[],"num_records":0}`
	if len(relationshipResponse) > 0 {
		relationshipResult = relationshipResponse[0]
	}
	return []exchange{
		// Without source_cluster_name, create_snapmirror first checks whether the source SVM is local.
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=srsvm", resp: `{"records":[{"name":"srsvm"}],"num_records":1}`},
		{method: http.MethodGet, path: clusterName, resp: `{"name":"contract-cluster","version":{"generation":9,"major":9,"minor":15}}`},
		{method: http.MethodGet, path: "/api/svm/peers?" + svmFields + "dtsvm&svm.name=srsvm", resp: `{"records":[{"uuid":"src-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/svm/peers?" + svmFields + "srsvm&svm.name=dtsvm", resp: `{"records":[{"uuid":"dst-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=srsvm", resp: `{"records":[{"name":"srsvm"}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=dtsvm", resp: `{"records":[{"name":"dtsvm"}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/storage/volumes?" + volFields + "srvol&svm.name=srsvm", resp: `{"records":[{"uuid":"src-vol","name":"srvol","type":"rw","state":"online","size":100,"svm":{"name":"srsvm"}}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/storage/volumes?" + volFields + "dtvol&svm.name=dtsvm", resp: `{"records":[{"uuid":"dst-vol","name":"dtvol","type":"dp","state":"online","size":100,"svm":{"name":"dtsvm"}}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/snapmirror/relationships?destination.path=dtsvm%3Adtvol&fields=uuid%2Cstate%2Chealthy%2Cunhealthy_reason%2Csource.path%2Csource.cluster.name%2Cdestination.path%2Cpolicy.name&max_records=2", resp: relationshipResult},
		{method: http.MethodGet, path: "/api/snapmirror/policies?fields=name%2Ctype%2Csync_type%2Cscope%2Csvm.name&max_records=500&name=Asynchronous", resp: `{"records":[{"name":"Asynchronous","type":"async","scope":"cluster"}],"num_records":1}`},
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

// unregisteredSourceScript scripts create_snapmirror on a DR cluster whose source SVM lives on a
// cluster that is not registered with the server. peer is the SVM peer lookup response.
func unregisteredSourceScript(peer string, includeCreate bool) []exchange {
	const (
		peerLookup = "/api/svm/peers?fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.svm.name=prodsvm&svm.name=drsvm"
		volFields  = "fields=uuid%2Cname%2Csvm.name%2Ctype%2Cstate%2Csize%2Cautosize.mode%2Cnas.path&max_records=2&name="
	)
	script := []exchange{
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=prodsvm", resp: `{"records":[],"num_records":0}`},
		{method: http.MethodGet, path: peerLookup, resp: peer},
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=drsvm", resp: `{"records":[{"name":"drsvm"}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/storage/volumes?" + volFields + "vol1_dr&svm.name=drsvm", resp: `{"records":[{"uuid":"dst-vol","name":"vol1_dr","type":"dp","state":"online","size":100,"svm":{"name":"drsvm"}}],"num_records":1}`},
		{method: http.MethodGet, path: "/api/snapmirror/relationships?destination.path=drsvm%3Avol1_dr&fields=uuid%2Cstate%2Chealthy%2Cunhealthy_reason%2Csource.path%2Csource.cluster.name%2Cdestination.path%2Cpolicy.name&max_records=2", resp: `{"records":[],"num_records":0}`},
		{method: http.MethodGet, path: "/api/snapmirror/policies?fields=name%2Ctype%2Csync_type%2Cscope%2Csvm.name&max_records=500&name=Asynchronous", resp: `{"records":[{"name":"Asynchronous","type":"async","scope":"cluster"}],"num_records":1}`},
	}
	if includeCreate {
		script = append(script,
			exchange{method: http.MethodPost, path: "/api/snapmirror/relationships",
				body:   `{"source":{"path":"prodsvm:vol1"},"destination":{"path":"drsvm:vol1_dr"},"policy":{"name":"Asynchronous"}}`,
				status: http.StatusAccepted, resp: `{"job":{"uuid":"job-1"}}`},
			exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1", resp: `{"uuid":"job-1","state":"success"}`},
		)
	}
	return script
}

func TestCreateSnapMirrorUnregisteredPeeredSource(t *testing.T) {
	peered := `{"records":[{"uuid":"p1","state":"peered","applications":["snapmirror"],"svm":{"name":"drsvm"},"peer":{"cluster":{"name":"prod-ontap"},"svm":{"name":"prodsvm"}}}],"num_records":1}`
	cs := newContractSession(t, "multiplex", unregisteredSourceScript(peered, true))
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": contractCluster,
		"source.path":              "prodsvm:vol1",
		"destination.path":         "drsvm:vol1_dr",
		"policy_name":              "Asynchronous",
	})
	assert.False(t, isErr)
	assert.Contains(t, text, "SnapMirror relationship created successfully")
	assert.Contains(t, text, "cluster prod-ontap, which is not registered")
}

func TestCreateSnapMirrorUnregisteredSourceBlocksWhenSVMPeerNotReady(t *testing.T) {
	pending := `{"records":[{"uuid":"p1","state":"pending","applications":["snapmirror"],"svm":{"name":"drsvm"},"peer":{"cluster":{"name":"prod-ontap"},"svm":{"name":"prodsvm"}}}],"num_records":1}`
	cs := newContractSession(t, "multiplex", unregisteredSourceScript(pending, false))
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": contractCluster,
		"source.path":              "prodsvm:vol1",
		"destination.path":         "drsvm:vol1_dr",
		"policy_name":              "Asynchronous",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, "SnapMirror preflight failed")
	assert.Contains(t, text, "is not peered (state=pending)")
}

func TestCreateSnapMirrorUnregisteredSourceAmbiguousPeer(t *testing.T) {
	const peerLookup = "/api/svm/peers?fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.svm.name=prodsvm&svm.name=drsvm"
	cs := newContractSession(t, "multiplex", []exchange{
		{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=prodsvm", resp: `{"records":[],"num_records":0}`},
		{method: http.MethodGet, path: peerLookup, resp: `{"records":[{"uuid":"p1","state":"peered","peer":{"cluster":{"name":"prod-a"},"svm":{"name":"prodsvm"}}},{"uuid":"p2","state":"peered","peer":{"cluster":{"name":"prod-b"},"svm":{"name":"prodsvm"}}}],"num_records":2}`},
	})
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": contractCluster,
		"source.path":              "prodsvm:vol1",
		"destination.path":         "drsvm:vol1_dr",
		"policy_name":              "Asynchronous",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, "more than one cluster (prod-a, prod-b)")
}

func TestCreateSnapMirrorBlocksWhenSourceSVMIsNeitherLocalNorPeered(t *testing.T) {
	const peerLookup = "/api/svm/peers?fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.svm.name=srsvm&svm.name=dtsvm"
	script := snapMirrorCreatePreflight()
	script[0].resp = `{"records":[],"num_records":0}`
	script = append([]exchange{script[0], {method: http.MethodGet, path: peerLookup, resp: `{"records":[],"num_records":0}`}}, script[1:]...)
	// The regular preflight then reports the missing source SVM and volume.
	for i := range script {
		if strings.Contains(script[i].path, "name=srsvm") && strings.HasPrefix(script[i].path, "/api/svm/svms") ||
			strings.Contains(script[i].path, "srvol&svm.name=srsvm") {
			script[i].resp = `{"records":[],"num_records":0}`
		}
	}
	cs := newContractSession(t, "multiplex", script)
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": contractCluster,
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Asynchronous",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, "SnapMirror preflight failed")
	assert.Contains(t, text, `source SVM "srsvm" was not found`)
}

// TestCreateSnapMirrorNonVolumeEndpoints checks that SVM DR, consistency group and S3 bucket
// paths pass the cross-cluster preflight without volume lookups and reach the create request.
func TestCreateSnapMirrorNonVolumeEndpoints(t *testing.T) {
	tests := []struct {
		name, source, destination, kind string
	}{
		{name: "SVM DR", source: "srsvm:", destination: "dtsvm:", kind: "svm endpoints"},
		{name: "consistency group", source: "srsvm:/cg/cg1", destination: "dtsvm:/cg/cg1_dst", kind: "consistency group endpoints"},
		{name: "S3 bucket", source: "srsvm:/bucket/b1", destination: "dtsvm:/bucket/b1-dr", kind: "s3 bucket endpoints"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// validate_replication runs the preflight once and create_snapmirror runs it again
			// before the create request, so each cluster sees the preflight twice.
			scripts := remoteSnapMirrorScripts(true, true, true, true)
			for cluster, script := range scripts {
				var preflight, create []exchange
				for _, e := range script {
					switch {
					case strings.HasPrefix(e.path, "/api/storage/volumes"):
						continue // no volume lookups for non-volume endpoints
					case strings.HasPrefix(e.path, "/api/snapmirror/relationships?"):
						e.path = strings.Replace(e.path, "destination.path=dtsvm%3Adtvol", "destination.path="+url.QueryEscape(tt.destination), 1)
					case e.method == http.MethodPost:
						e.body = `{"source":{"path":"` + tt.source + `","cluster":{"name":"source-ontap"}},"destination":{"path":"` + tt.destination + `"},"policy":{"name":"Asynchronous"}}`
						create = append(create, e)
						continue
					case strings.HasPrefix(e.path, "/api/cluster/jobs/"):
						create = append(create, e)
						continue
					}
					preflight = append(preflight, e)
				}
				scripts[cluster] = append(append(slices.Clone(preflight), preflight...), create...)
			}
			cs := newMultiClusterSession(t, "multiplex", scripts)
			args := map[string]any{
				"destination_cluster_name": "destination",
				"source_cluster_name":      "source",
				"source.path":              tt.source,
				"destination.path":         tt.destination,
				"policy_name":              "Asynchronous",
			}
			text, isErr := callTool(t, cs, "validate_replication", args)
			assert.False(t, isErr)
			assert.Contains(t, text, `"can_replicate":true`)
			assert.Contains(t, text, tt.kind+"; volume existence, state, type and size checks apply only to volume endpoints and were skipped")

			text, isErr = callTool(t, cs, "create_snapmirror", args)
			assert.False(t, isErr)
			assert.Contains(t, text, "SnapMirror relationship created successfully")
		})
	}
}

// withPolicy returns remoteSnapMirrorScripts with the destination policy lookup answering resp
// for policy name, and the create request using that policy.
func withPolicy(scripts map[string][]exchange, name, resp string) map[string][]exchange {
	for cluster, script := range scripts {
		for i, e := range script {
			switch {
			case strings.HasPrefix(e.path, "/api/snapmirror/policies?"):
				script[i].path = strings.Replace(e.path, "name=Asynchronous", "name="+name, 1)
				script[i].resp = resp
			case e.method == http.MethodPost:
				script[i].body = strings.Replace(e.body, `"name":"Asynchronous"`, `"name":"`+name+`"`, 1)
			}
		}
		scripts[cluster] = script
	}
	return scripts
}

func TestValidateReplicationCrossClusterSyncPolicy(t *testing.T) {
	scripts := withPolicy(remoteSnapMirrorScripts(true, true, true, true), "StrictSync",
		`{"records":[{"name":"StrictSync","type":"sync","sync_type":"strict_sync","scope":"cluster"}],"num_records":1}`)
	dst := scripts["destination"]
	scripts["destination"] = dst[:len(dst)-2] // validate_replication sends no create request
	cs := newMultiClusterSession(t, "multiplex", scripts)
	text, isErr := callTool(t, cs, "validate_replication", map[string]any{
		"destination_cluster_name": "destination",
		"source_cluster_name":      "source",
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "StrictSync",
	})
	assert.False(t, isErr)
	assert.Contains(t, text, `"can_replicate":true`)
	assert.Contains(t, text, `synchronous SnapMirror policy \"StrictSync\" exists on destination cluster destination (sync_type=strict_sync)`)
	assert.Contains(t, text, "the bundled asynchronous XDP compatibility matrix does not apply")
}

func TestCreateSnapMirrorBlocksUnsupportedPolicyType(t *testing.T) {
	scripts := remoteSnapMirrorScripts(true, true, true, true)
	dst := scripts["destination"]
	scripts["destination"] = dst[:len(dst)-2] // the create request is not sent
	scripts = withPolicy(scripts, "Odd", `{"records":[{"name":"Odd","type":"mystery","scope":"cluster"}],"num_records":1}`)
	cs := newMultiClusterSession(t, "multiplex", scripts)
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": "destination",
		"source_cluster_name":      "source",
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Odd",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, `has unsupported type "mystery"; expected async, sync or continuous`)
}

func TestCreateSnapMirrorPolicyFromAnotherSVMIsNotUsed(t *testing.T) {
	scripts := remoteSnapMirrorScripts(true, true, true, true)
	dst := scripts["destination"]
	scripts["destination"] = dst[:len(dst)-2] // the create request is not sent
	scripts = withPolicy(scripts, "Mirror", `{"records":[`+
		`{"name":"Mirror","type":"async","scope":"svm","svm":{"name":"othersvm1"}},`+
		`{"name":"Mirror","type":"async","scope":"svm","svm":{"name":"othersvm2"}}],"num_records":2}`)
	cs := newMultiClusterSession(t, "multiplex", scripts)
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": "destination",
		"source_cluster_name":      "source",
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Mirror",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, `SnapMirror policy "Mirror" was not found on destination SVM dtsvm or at cluster scope on destination cluster destination`)
}

func TestCreateSnapMirrorUsesDestinationSVMPolicy(t *testing.T) {
	scripts := withPolicy(remoteSnapMirrorScripts(true, true, true, true), "Mirror", `{"records":[`+
		`{"name":"Mirror","type":"async","scope":"svm","svm":{"name":"othersvm"}},`+
		`{"name":"Mirror","type":"async","scope":"svm","svm":{"name":"dtsvm"}}],"num_records":2}`)
	cs := newMultiClusterSession(t, "multiplex", scripts)
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": "destination",
		"source_cluster_name":      "source",
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:dtvol",
		"policy_name":              "Mirror",
	})
	assert.False(t, isErr)
	assert.Contains(t, text, "SnapMirror relationship created successfully")
}

func TestCreateSnapMirrorRejectsMixedEndpointKinds(t *testing.T) {
	cs := newContractSession(t, "multiplex", nil)
	text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
		"destination_cluster_name": contractCluster,
		"source.path":              "srsvm:srvol",
		"destination.path":         "dtsvm:/cg/cg1",
		"policy_name":              "Asynchronous",
	})
	assert.True(t, isErr)
	assert.Contains(t, text, "source.path is a volume endpoint but destination.path is a consistency group endpoint")
}

func TestCreateSnapMirrorReuseReportsRelationshipState(t *testing.T) {
	tests := []struct {
		name, state, health, want string
	}{
		{name: "uninitialized", state: "uninitialized", health: `"healthy":true`, want: "run initialize_snapmirror, or modify_snapmirror with operation initialize"},
		{name: "broken off", state: "broken_off", health: `"healthy":true`, want: "run resync_snapmirror, or modify_snapmirror with operation resync"},
		{name: "paused", state: "paused", health: `"healthy":true`, want: "run modify_snapmirror with operation resume"},
		{name: "unhealthy", state: "snapmirrored", health: `"healthy":false,"unhealthy_reason":[{"message":"Transfer failed."}]`, want: "it is replicating (state=snapmirrored); it is unhealthy: Transfer failed."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			relationship := `{"records":[{"uuid":"relationship-1","state":"` + tt.state + `",` + tt.health + `,"source":{"path":"srsvm:srvol"},"destination":{"path":"dtsvm:dtvol"},"policy":{"name":"Asynchronous"}}],"num_records":1}`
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
			assert.Contains(t, text, "matching SnapMirror relationship already exists, so no new relationship was created")
			assert.Contains(t, text, tt.want)
		})
	}
}

func TestCreateSnapMirrorDestinationClusterName(t *testing.T) {
	createBody := `{"source":{"path":"srsvm:srvol"},"destination":{"path":"dtsvm:dtvol"},"policy":{"name":"Asynchronous"}}`
	t.Run("destination_cluster_name is accepted", func(t *testing.T) {
		cs := newContractSession(t, "multiplex", append(snapMirrorCreatePreflight(),
			exchange{method: http.MethodPost, path: "/api/snapmirror/relationships", body: createBody, status: http.StatusAccepted, resp: `{"job":{"uuid":"job-1"}}`},
			exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1", resp: `{"uuid":"job-1","state":"success"}`}))
		text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
			"destination_cluster_name": contractCluster,
			"source.path":              "srsvm:srvol",
			"destination.path":         "dtsvm:dtvol",
			"policy_name":              "Asynchronous",
		})
		assert.False(t, isErr)
		assert.Contains(t, text, "SnapMirror relationship created successfully")
	})

	t.Run("destination_cluster_name is required", func(t *testing.T) {
		cs := newContractSession(t, "multiplex", nil)
		text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
			"source.path":      "srsvm:srvol",
			"destination.path": "dtsvm:dtvol",
			"policy_name":      "Asynchronous",
		})
		assert.True(t, isErr)
		assert.Contains(t, text, "destination_cluster_name")
	})
}

func TestCreateSnapMirrorSmallerDestination(t *testing.T) {
	tests := []struct {
		name, autosize, want string
		created              bool
	}{
		{name: "autosize grow passes", autosize: "grow", created: true, want: "SnapMirror relationship created successfully"},
		{name: "autosize grow_shrink passes", autosize: "grow_shrink", created: true, want: "SnapMirror relationship created successfully"},
		{name: "autosize off blocks", autosize: "off", want: "is smaller than the source volume (50 < 100 bytes) and autosize mode is off"},
		{name: "unknown autosize blocks", want: "autosize mode is unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			script := snapMirrorCreatePreflight()
			for i := range script {
				if strings.Contains(script[i].path, "dtvol&svm.name=dtsvm") {
					autosize := ""
					if tt.autosize != "" {
						autosize = `"autosize":{"mode":"` + tt.autosize + `"},`
					}
					script[i].resp = `{"records":[{"uuid":"dst-vol","name":"dtvol","type":"dp","state":"online","size":50,` + autosize + `"svm":{"name":"dtsvm"}}],"num_records":1}`
				}
			}
			if tt.created {
				script = append(script,
					exchange{method: http.MethodPost, path: "/api/snapmirror/relationships", body: `{"source":{"path":"srsvm:srvol"},"destination":{"path":"dtsvm:dtvol"},"policy":{"name":"Asynchronous"}}`, status: http.StatusAccepted, resp: `{"job":{"uuid":"job-1"}}`},
					exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1", resp: `{"uuid":"job-1","state":"success"}`})
			}
			cs := newContractSession(t, "multiplex", script)
			text, isErr := callTool(t, cs, "create_snapmirror", map[string]any{
				"destination_cluster_name": contractCluster,
				"source.path":              "srsvm:srvol",
				"destination.path":         "dtsvm:dtvol",
				"policy_name":              "Asynchronous",
			})
			assert.Equal(t, isErr, !tt.created)
			assert.Contains(t, text, tt.want)
		})
	}
}

func remoteSnapMirrorScripts(sourcePeerAvailable, destinationPeerAvailable, sourceSVMPeerAvailable, destinationSVMPeerAvailable bool) map[string][]exchange { // nolint:unparam
	const lifFields = "fields=name%2Cenabled%2Cstate%2Cip.address%2Clocation.home_node.name&max_records=500&services=intercluster_core"
	const clusterPeerFields = "fields=name%2Cuuid%2Cstatus&max_records=500&remote.name="
	const svmPeerFields = "fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.cluster.name="
	const volumeFields = "fields=uuid%2Cname%2Csvm.name%2Ctype%2Cstate%2Csize%2Cautosize.mode%2Cnas.path&max_records=2&name="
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
		path: "/api/snapmirror/relationships?destination.path=dtsvm%3Adtvol&fields=uuid%2Cstate%2Chealthy%2Cunhealthy_reason%2Csource.path%2Csource.cluster.name%2Cdestination.path%2Cpolicy.name&max_records=2",
		resp: `{"records":[],"num_records":0}`,
	}
	policy := exchange{method: http.MethodGet,
		path: "/api/snapmirror/policies?fields=name%2Ctype%2Csync_type%2Cscope%2Csvm.name&max_records=500&name=Asynchronous",
		resp: `{"records":[{"name":"Asynchronous","type":"async","scope":"cluster"}],"num_records":1}`,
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
