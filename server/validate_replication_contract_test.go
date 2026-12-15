package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/netapp/ontap-mcp/assert"
)

func TestValidateReplicationContract(t *testing.T) {
	const (
		sourceCluster      = "source"
		destinationCluster = "destination"
		sourceONTAPName    = "source-ontap"
		destinationONTAP   = "destination-ontap"
		sourceSVM          = "source-svm"
		destinationSVM     = "destination-svm"
		lifFields          = "fields=name%2Cenabled%2Cstate%2Cip.address%2Clocation.home_node.name&max_records=500&services=intercluster_core"
		clusterPeerFields  = "fields=name%2Cuuid%2Cstatus&max_records=500&remote.name="
		svmPeerFields      = "fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.cluster.name="
	)
	clusterInfo := func(name string, major, minor int) exchange {
		return exchange{
			method: http.MethodGet,
			path:   "/api/cluster?fields=*",
			resp:   `{"name":"` + name + `","version":{"generation":9,"major":` + strconv.Itoa(major) + `,"minor":` + strconv.Itoa(minor) + `}}`,
		}
	}
	interclusterLIFs := exchange{
		method: http.MethodGet,
		path:   "/api/network/ip/interfaces?" + lifFields,
		resp:   `{"num_records":1,"records":[{"name":"icl1","enabled":true,"state":"up","location":{"home_node":{"name":"node1"}}}]}`,
	}
	clusterNodes := exchange{
		method: http.MethodGet,
		path:   "/api/cluster/nodes?max_records=500",
		resp:   `{"num_records":1,"records":[{}]}`,
	}
	clusterPeer := func(name string) exchange {
		return exchange{
			method: http.MethodGet,
			path:   "/api/cluster/peers?" + clusterPeerFields + name,
			resp:   `{"num_records":1,"records":[{"name":"` + name + `","uuid":"peer-uuid","status":{"state":"available"}}]}`,
		}
	}
	svmPeer := func(localSVM, peerCluster, peerSVM string) exchange {
		return exchange{
			method: http.MethodGet,
			path:   "/api/svm/peers?" + svmPeerFields + peerCluster + "&peer.svm.name=" + peerSVM + "&svm.name=" + localSVM,
			resp:   `{"num_records":1,"records":[{"uuid":"svm-peer-uuid","state":"peered","applications":["snapmirror"]}]}`,
		}
	}

	scripts := map[string][]exchange{
		sourceCluster: {
			interclusterLIFs,
			clusterNodes,
			clusterInfo(sourceONTAPName, 16, 1),
			clusterPeer(destinationONTAP),
			svmPeer(sourceSVM, destinationONTAP, destinationSVM),
			replicationSVM(sourceSVM),
		},
		destinationCluster: {
			interclusterLIFs,
			clusterNodes,
			clusterInfo(destinationONTAP, 15, 1),
			clusterPeer(sourceONTAPName),
			svmPeer(destinationSVM, sourceONTAPName, sourceSVM),
			replicationSVM(destinationSVM),
		},
	}
	cs := newMultiClusterSession(t, "multiplex", scripts)
	text, isErr := callTool(t, cs, "validate_replication", map[string]any{
		"source_cluster_name":      sourceCluster,
		"destination_cluster_name": destinationCluster,
		"source_svm":               sourceSVM,
		"destination_svm":          destinationSVM,
	})
	assert.False(t, isErr)

	var response ValidateReplicationResponse
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatalf("decoding tool output %q: %v", text, err)
	}
	assert.True(t, response.CanReplicate)
	assert.Equal(t, response.SourceVersion, "9.16.1")
	assert.Equal(t, response.DestinationVersion, "9.15.1")
	assert.Equal(t, len(response.Checks), 11)
	assert.Equal(t, len(response.MissingPrerequisites), 0)
	for _, check := range response.Checks {
		if !check.Passed || !check.Verifiable {
			t.Errorf("check %q was not satisfied: %#v", check.Name, check)
		}
	}
}

func replicationSVM(name string) exchange {
	return exchange{
		method: http.MethodGet,
		path:   "/api/svm/svms?fields=name&max_records=2&name=" + name,
		resp:   `{"num_records":1,"records":[{"name":"` + name + `"}]}`,
	}
}

func TestValidateReplicationContractCrossClusterProtectWorkflow(t *testing.T) {
	tests := []struct {
		name               string
		sourcePeer         bool
		destinationPeer    bool
		sourceSVMPeer      bool
		destinationSVMPeer bool
		wantBlocked        string
	}{
		{name: "blocks when cluster peer is missing", destinationPeer: true, sourceSVMPeer: true, destinationSVMPeer: true, wantBlocked: "no cluster peer relationship"},
		{name: "blocks when SVM peer is missing", sourcePeer: true, destinationPeer: true, destinationSVMPeer: true, wantBlocked: "no SVM peer relationship"},
		{name: "proceeds when clusters and SVMs are peered", sourcePeer: true, destinationPeer: true, sourceSVMPeer: true, destinationSVMPeer: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			allowCreate := tt.wantBlocked == ""
			cs := newMultiClusterSession(t, "multiplex", crossClusterProtectScripts(tt.sourcePeer, tt.destinationPeer, tt.sourceSVMPeer, tt.destinationSVMPeer, allowCreate))
			args := map[string]any{
				"source_cluster_name":      "source",
				"destination_cluster_name": "destination",
				"source.path":              "srsvm:srvol",
				"destination.path":         "dtsvm:dtvol",
				"policy_name":              "Asynchronous",
			}
			text, isErr := callTool(t, cs, "validate_replication", args)
			assert.False(t, isErr)

			var response ValidateReplicationResponse
			if err := json.Unmarshal([]byte(text), &response); err != nil {
				t.Fatalf("decoding tool output %q: %v", text, err)
			}
			if tt.wantBlocked != "" {
				assert.False(t, response.CanReplicate)
				assert.Contains(t, response.Message, tt.wantBlocked)
				return
			}

			assert.True(t, response.CanReplicate)
			_, isErr = callTool(t, cs, "create_snapmirror", map[string]any{
				"source_cluster_name":      "source",
				"destination_cluster_name": "destination",
				"source.path":              "srsvm:srvol",
				"destination.path":         "dtsvm:dtvol",
				"policy_name":              "Asynchronous",
			})
			assert.False(t, isErr)
		})
	}
}

func crossClusterProtectScripts(sourcePeerAvailable, destinationPeerAvailable, sourceSVMPeerAvailable, destinationSVMPeerAvailable, includeCreate bool) map[string][]exchange {
	const (
		lifFields         = "fields=name%2Cenabled%2Cstate%2Cip.address%2Clocation.home_node.name&max_records=500&services=intercluster_core"
		clusterPeerFields = "fields=name%2Cuuid%2Cstatus&max_records=500&remote.name="
		svmPeerFields     = "fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.cluster.name="
		volumeFields      = "fields=uuid%2Cname%2Csvm.name%2Ctype%2Cstate%2Csize%2Cautosize.mode%2Cnas.path&max_records=2&name="
	)
	lifs := exchange{method: http.MethodGet, path: "/api/network/ip/interfaces?" + lifFields,
		resp: `{"records":[{"name":"icl1","enabled":true,"state":"up","location":{"home_node":{"name":"node1"}}}],"num_records":1}`}
	nodeCount := exchange{method: http.MethodGet, path: "/api/cluster/nodes?max_records=500", resp: `{"num_records":1}`}
	sourceCluster := exchange{method: http.MethodGet, path: "/api/cluster?fields=*",
		resp: `{"name":"source-ontap","version":{"generation":9,"major":16,"minor":1}}`}
	destinationCluster := exchange{method: http.MethodGet, path: "/api/cluster?fields=*",
		resp: `{"name":"destination-ontap","version":{"generation":9,"major":15,"minor":1}}`}
	sourcePeerResponse, destinationPeerResponse := `{"records":[],"num_records":0}`, `{"records":[],"num_records":0}`
	if sourcePeerAvailable {
		sourcePeerResponse = `{"records":[{"name":"destination-ontap","uuid":"peer-1","status":{"state":"available"}}],"num_records":1}`
	}
	if destinationPeerAvailable {
		destinationPeerResponse = `{"records":[{"name":"source-ontap","uuid":"peer-2","status":{"state":"available"}}],"num_records":1}`
	}
	sourcePeer := exchange{method: http.MethodGet, path: "/api/cluster/peers?" + clusterPeerFields + "destination-ontap", resp: sourcePeerResponse}
	destinationPeer := exchange{method: http.MethodGet, path: "/api/cluster/peers?" + clusterPeerFields + "source-ontap", resp: destinationPeerResponse}
	sourceSVMPeerResponse := `{"records":[],"num_records":0}`
	if sourceSVMPeerAvailable {
		sourceSVMPeerResponse = `{"num_records":1,"records":[{"uuid":"src-svm-peer","state":"peered","applications":["snapmirror"]}]}`
	}
	destinationSVMPeerResponse := `{"records":[],"num_records":0}`
	if destinationSVMPeerAvailable {
		destinationSVMPeerResponse = `{"num_records":1,"records":[{"uuid":"dst-svm-peer","state":"peered","applications":["snapmirror"]}]}`
	}
	sourceSVMPeer := exchange{method: http.MethodGet, path: "/api/svm/peers?" + svmPeerFields + "destination-ontap&peer.svm.name=dtsvm&svm.name=srsvm",
		resp: sourceSVMPeerResponse}
	destinationSVMPeer := exchange{method: http.MethodGet, path: "/api/svm/peers?" + svmPeerFields + "source-ontap&peer.svm.name=srsvm&svm.name=dtsvm",
		resp: destinationSVMPeerResponse}
	sourceVolume := exchange{method: http.MethodGet, path: "/api/storage/volumes?" + volumeFields + "srvol&svm.name=srsvm",
		resp: `{"records":[{"uuid":"src-vol","name":"srvol","type":"rw","state":"online","size":100,"svm":{"name":"srsvm"}}],"num_records":1}`}
	destinationVolume := exchange{method: http.MethodGet, path: "/api/storage/volumes?" + volumeFields + "dtvol&svm.name=dtsvm",
		resp: `{"records":[{"uuid":"dst-vol","name":"dtvol","type":"dp","state":"online","size":100,"svm":{"name":"dtsvm"}}],"num_records":1}`}
	relationship := exchange{method: http.MethodGet,
		path: "/api/snapmirror/relationships?destination.path=dtsvm%3Adtvol&fields=uuid%2Cstate%2Chealthy%2Cunhealthy_reason%2Csource.path%2Csource.cluster.name%2Cdestination.path%2Cpolicy.name&max_records=2",
		resp: `{"records":[],"num_records":0}`}
	policy := exchange{method: http.MethodGet, path: "/api/snapmirror/policies?fields=name%2Ctype%2Csync_type%2Cscope%2Csvm.name&max_records=500&name=Asynchronous",
		resp: `{"records":[{"name":"Asynchronous","type":"async","scope":"cluster"}],"num_records":1}`}

	sourceChecks := []exchange{
		lifs,
		nodeCount,
		sourceCluster,
		sourcePeer,
		sourceSVMPeer,
		replicationSVM("srsvm"),
		sourceVolume,
	}
	destinationChecks := []exchange{
		lifs,
		nodeCount,
		destinationCluster,
		destinationPeer,
		destinationSVMPeer,
		replicationSVM("dtsvm"),
		destinationVolume,
		relationship,
		policy,
	}
	scripts := map[string][]exchange{
		"source":      append([]exchange(nil), sourceChecks...),
		"destination": append([]exchange(nil), destinationChecks...),
	}
	if includeCreate {
		scripts["source"] = append(scripts["source"], sourceChecks...)
		scripts["destination"] = append(scripts["destination"], destinationChecks...)
		scripts["destination"] = append(scripts["destination"],
			exchange{method: http.MethodPost, path: "/api/snapmirror/relationships",
				body:   `{"source":{"path":"srsvm:srvol","cluster":{"name":"source-ontap"}},"destination":{"path":"dtsvm:dtvol"},"policy":{"name":"Asynchronous"}}`,
				status: http.StatusAccepted, resp: `{"job":{"uuid":"job-1"}}`},
			exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1", resp: `{"uuid":"job-1","state":"success"}`},
		)
	}
	return scripts
}

func TestValidateReplicationContractRequiresEndpointsForSameCluster(t *testing.T) {
	cs := newMultiClusterSession(t, "multiplex", map[string][]exchange{
		contractCluster: {},
	})
	text, isErr := callTool(t, cs, "validate_replication", map[string]any{
		"source_cluster_name":      contractCluster,
		"destination_cluster_name": contractCluster,
	})
	assert.True(t, isErr)
	assert.Contains(t, text, "requires source_svm/destination_svm or source.path/destination.path")
}

type replicationProtectCase struct {
	name                     string
	sourceSVMExists          bool
	destinationSVMExists     bool
	sourceState              string
	sourceType               string
	destinationState         string
	destinationType          string
	sourceVolumeMissing      bool
	destinationVolumeMissing bool
	differentSVM             bool
	svmPeer                  bool
	wantBlocked              string
}

func TestValidateReplicationContractProtectWorkflow(t *testing.T) {
	tests := []replicationProtectCase{
		{name: "source SVM missing", destinationSVMExists: true, differentSVM: true, wantBlocked: `source SVM "srsvm" was not found`},
		{name: "destination SVM missing", sourceSVMExists: true, differentSVM: true, wantBlocked: `destination SVM "dtsvm" was not found`},
		{name: "same cluster same SVM succeeds", sourceSVMExists: true, destinationSVMExists: true},
		{name: "source volume missing", sourceSVMExists: true, destinationSVMExists: true, sourceVolumeMissing: true, wantBlocked: "source volume srsvm:srvol was not found"},
		{name: "destination volume missing", sourceSVMExists: true, destinationSVMExists: true, destinationVolumeMissing: true, wantBlocked: "destination volume srsvm:dtvol was not found"},
		{name: "source volume offline", sourceSVMExists: true, destinationSVMExists: true, sourceState: "offline", wantBlocked: "source volume srsvm:srvol is not online"},
		{name: "source volume has ls type", sourceSVMExists: true, destinationSVMExists: true, sourceType: "ls", wantBlocked: `source volume srsvm:srvol has an unsupported replication source type "ls"`},
		{name: "destination volume offline", sourceSVMExists: true, destinationSVMExists: true, destinationState: "offline", wantBlocked: "destination volume srsvm:dtvol is not online"},
		{name: "destination volume has rw type", sourceSVMExists: true, destinationSVMExists: true, destinationType: "rw", wantBlocked: "destination volume srsvm:dtvol is not a data-protection volume"},
		{name: "different SVMs block without SVM peer", sourceSVMExists: true, destinationSVMExists: true, differentSVM: true, wantBlocked: "has no SVM peer relationship"},
		{name: "different SVMs proceed when peered", sourceSVMExists: true, destinationSVMExists: true, differentSVM: true, svmPeer: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourceSVM, destinationSVM := "srsvm", "dtsvm"
			if !tt.differentSVM {
				destinationSVM = sourceSVM
			}
			cs := newContractSession(t, "multiplex", protectWorkflowScript(tt, sourceSVM, destinationSVM))
			args := map[string]any{
				"source_cluster_name":      contractCluster,
				"destination_cluster_name": contractCluster,
				"source.path":              sourceSVM + ":srvol",
				"destination.path":         destinationSVM + ":dtvol",
				"policy_name":              "Asynchronous",
			}
			text, isErr := callTool(t, cs, "validate_replication", args)
			assert.False(t, isErr)

			var response ValidateReplicationResponse
			if err := json.Unmarshal([]byte(text), &response); err != nil {
				t.Fatalf("decoding tool output %q: %v", text, err)
			}
			if tt.wantBlocked == "" {
				assert.True(t, response.CanReplicate)
				text, isErr = callTool(t, cs, "create_snapmirror", args)
				assert.False(t, isErr)
				assert.Contains(t, text, "SnapMirror relationship created successfully")
				return
			}

			assert.False(t, response.CanReplicate)
			assert.Contains(t, response.Message, tt.wantBlocked)
		})
	}
}

func protectWorkflowScript(tt replicationProtectCase, sourceSVM, destinationSVM string) []exchange {
	const (
		volumeFields = "fields=uuid%2Cname%2Csvm.name%2Ctype%2Cstate%2Csize%2Cautosize.mode%2Cnas.path&max_records=2&name="
		peerFields   = "fields=uuid%2Cstate%2Capplications%2Csvm.name%2Cpeer.cluster.name%2Cpeer.svm.name&max_records=500&peer.cluster.name=contract-cluster&peer.svm.name="
	)
	sourceState, sourceType := tt.sourceState, tt.sourceType
	destinationState, destinationType := tt.destinationState, tt.destinationType
	if sourceState == "" {
		sourceState = "online"
	}
	if sourceType == "" {
		sourceType = "rw"
	}
	if destinationState == "" {
		destinationState = "online"
	}
	if destinationType == "" {
		destinationType = "dp"
	}
	sourceVolumeResponse := `{"records":[{"uuid":"src-vol","name":"srvol","type":"` + sourceType + `","state":"` + sourceState + `","size":100,"svm":{"name":"` + sourceSVM + `"}}],"num_records":1}`
	if tt.sourceVolumeMissing {
		sourceVolumeResponse = `{"records":[],"num_records":0}`
	}
	destinationVolumeResponse := `{"records":[{"uuid":"dst-vol","name":"dtvol","type":"` + destinationType + `","state":"` + destinationState + `","size":100,"svm":{"name":"` + destinationSVM + `"}}],"num_records":1}`
	if tt.destinationVolumeMissing {
		destinationVolumeResponse = `{"records":[],"num_records":0}`
	}

	script := []exchange{
		{method: http.MethodGet, path: "/api/cluster?fields=*", resp: `{"name":"contract-cluster","version":{"generation":9,"major":9,"minor":15}}`},
	}
	if !strings.EqualFold(sourceSVM, destinationSVM) {
		sourcePeerResponse, destinationPeerResponse := `{"records":[],"num_records":0}`, `{"records":[],"num_records":0}`
		if tt.svmPeer {
			sourcePeerResponse = `{"records":[{"uuid":"src-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`
			destinationPeerResponse = `{"records":[{"uuid":"dst-peer","state":"peered","applications":["snapmirror"]}],"num_records":1}`
		}
		script = append(script,
			exchange{method: http.MethodGet, path: "/api/svm/peers?" + peerFields + destinationSVM + "&svm.name=" + sourceSVM, resp: sourcePeerResponse},
			exchange{method: http.MethodGet, path: "/api/svm/peers?" + peerFields + sourceSVM + "&svm.name=" + destinationSVM, resp: destinationPeerResponse},
		)
	}
	sourceSVMResponse, destinationSVMResponse := `{"records":[],"num_records":0}`, `{"records":[],"num_records":0}`
	if tt.sourceSVMExists {
		sourceSVMResponse = `{"records":[{"name":"` + sourceSVM + `"}],"num_records":1}`
	}
	if tt.destinationSVMExists {
		destinationSVMResponse = `{"records":[{"name":"` + destinationSVM + `"}],"num_records":1}`
	}
	script = append(script,
		exchange{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=" + sourceSVM, resp: sourceSVMResponse},
		exchange{method: http.MethodGet, path: "/api/svm/svms?fields=name&max_records=2&name=" + destinationSVM, resp: destinationSVMResponse},
		exchange{method: http.MethodGet, path: "/api/storage/volumes?" + volumeFields + "srvol&svm.name=" + sourceSVM,
			resp: sourceVolumeResponse},
		exchange{method: http.MethodGet, path: "/api/storage/volumes?" + volumeFields + "dtvol&svm.name=" + destinationSVM,
			resp: destinationVolumeResponse},
		exchange{method: http.MethodGet, path: "/api/snapmirror/relationships?destination.path=" + destinationSVM + "%3Adtvol&fields=uuid%2Cstate%2Chealthy%2Cunhealthy_reason%2Csource.path%2Csource.cluster.name%2Cdestination.path%2Cpolicy.name&max_records=2", resp: `{"records":[],"num_records":0}`},
		exchange{method: http.MethodGet, path: "/api/snapmirror/policies?fields=name%2Ctype%2Csync_type%2Cscope%2Csvm.name&max_records=500&name=Asynchronous", resp: `{"records":[{"name":"Asynchronous","type":"async","scope":"cluster"}],"num_records":1}`},
	)
	if tt.wantBlocked == "" {
		createChecks := append([]exchange(nil), script...)
		script = append(script, createChecks...)
		script = append(script,
			exchange{method: http.MethodPost, path: "/api/snapmirror/relationships",
				body:   `{"source":{"path":"` + sourceSVM + `:srvol"},"destination":{"path":"` + destinationSVM + `:dtvol"},"policy":{"name":"Asynchronous"}}`,
				status: http.StatusAccepted, resp: `{"job":{"uuid":"job-1"}}`},
			exchange{method: http.MethodGet, path: "/api/cluster/jobs/job-1", resp: `{"uuid":"job-1","state":"success"}`},
		)
	}
	return script
}
