package main

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/carlmjohnson/requests"
	"github.com/netapp/ontap-mcp/config"
)

func TestSnapMirror(t *testing.T) {
	SkipIfMissing(t, CheckTools)

	tests := []struct {
		name             string
		input            string
		expectedOntapErr string
		verifyAPI        ontapVerifier
	}{
		{
			name:             "Clean source SVM",
			input:            ClusterStr + "delete " + rn("srsvm") + " svm",
			expectedOntapErr: "because it does not exist",
			verifyAPI:        ontapVerifier{api: "api/svm/svms?name=" + rn("srsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Clean destination SVM",
			input:            ClusterStr + "delete " + rn("dtsvm") + " svm",
			expectedOntapErr: "because it does not exist",
			verifyAPI:        ontapVerifier{api: "api/svm/svms?name=" + rn("dtsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Create source SVM",
			input:            ClusterStr + "create " + rn("srsvm") + " svm",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/svm/svms?name=" + rn("srsvm"), validationFunc: createObject},
		},
		{
			name:             "Create destination SVM",
			input:            ClusterStr + "create " + rn("dtsvm") + " svm",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/svm/svms?name=" + rn("dtsvm"), validationFunc: createObject},
		},
		{
			name:             "Create SVM peer",
			input:            "Create the SVM peer relationship from the " + rn("srsvm") + " SVM on the " + Cluster + " cluster to the " + rn("dtsvm") + " SVM on the " + Cluster + " cluster",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/svm/peers?svm.name=" + rn("srsvm") + "&peer.svm.name=" + rn("dtsvm"), validationFunc: createObject},
		},
		{
			name:             "Clean source volume",
			input:            ClusterStr + "delete volume " + rn("srvol") + " in " + rn("srsvm") + " svm",
			expectedOntapErr: "because it does not exist",
			verifyAPI:        ontapVerifier{api: "api/storage/volumes?name=" + rn("srvol") + "&svm.name=" + rn("srsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Clean destination volume",
			input:            ClusterStr + "delete volume " + rn("dtvol") + " in " + rn("dtsvm") + " svm",
			expectedOntapErr: "because it does not exist",
			verifyAPI:        ontapVerifier{api: "api/storage/volumes?name=" + rn("dtvol") + "&svm.name=" + rn("dtsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Create source volume",
			input:            ClusterStr + "create a 100MB volume named " + rn("srvol") + " on the " + rn("srsvm") + " svm and the harvest_vc_aggr aggregate",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/storage/volumes?name=" + rn("srvol") + "&svm.name=" + rn("srsvm"), validationFunc: createObject},
		},
		{
			name:             "Create destination volume",
			input:            ClusterStr + "create a 100MB volume named " + rn("dtvol") + " on the " + rn("dtsvm") + " svm and the harvest_vc_aggr aggregate with dp type",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/storage/volumes?name=" + rn("dtvol") + "&svm.name=" + rn("dtsvm"), validationFunc: createObject},
		},
		{
			name:             "Create SnapMirror relationship",
			input:            ClusterStr + "create a snapmirror relationship from source svm " + rn("srsvm") + " and source volume " + rn("srvol") + " to destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol") + " with policy name Asynchronous",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "Asynchronous", "uninitialized", false)},
		},
		{
			name:             "Update SnapMirror relationship",
			input:            ClusterStr + "update a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol") + " with transfer schedule name to hourly",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "Asynchronous", "uninitialized", false)},
		},
		{
			name:             "Update SnapMirror relationship 2",
			input:            ClusterStr + "update a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol") + " with policy name MirrorAndVault",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "MirrorAndVault", "uninitialized", false)},
		},
		{
			name:             "Initialize SnapMirror relationship",
			input:            ClusterStr + "initialize a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol"),
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "MirrorAndVault", "snapmirrored", true)},
		},
		{
			name:             "Break SnapMirror relationship",
			input:            ClusterStr + "break a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol"),
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "MirrorAndVault", "broken_off", false)},
		},
		{
			name:             "Resync SnapMirror relationship",
			input:            ClusterStr + "resync a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol"),
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "MirrorAndVault", "snapmirrored", false)},
		},
		{
			name:             "Pause SnapMirror relationship",
			input:            ClusterStr + "pause a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol"),
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "MirrorAndVault", "paused", false)},
		},
		{
			name:             "Resume SnapMirror relationship",
			input:            ClusterStr + "resume a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol"),
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(true, "MirrorAndVault", "snapmirrored", false)},
		},
		{
			name:             "Delete SnapMirror relationship",
			input:            ClusterStr + "delete a snapmirror relationship of destination svm " + rn("dtsvm") + " and destination volume " + rn("dtvol"),
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/snapmirror/relationships?destination.path=" + rn("dtsvm") + ":" + rn("dtvol") + "&fields=state,policy.name", validationFunc: verifySnapMirror(false, "", "", false)},
		},
		{
			name:             "Clean source volume",
			input:            ClusterStr + "delete volume " + rn("srvol") + " in " + rn("srsvm") + " svm",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/storage/volumes?name=" + rn("srvol") + "&svm.name=" + rn("srsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Clean destination volume",
			input:            ClusterStr + "delete volume " + rn("dtvol") + " in " + rn("dtsvm") + " svm",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/storage/volumes?name=" + rn("dtvol") + "&svm.name=" + rn("dtsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Clean SVM peer",
			input:            "Delete the SVM peer relationship from the " + rn("srsvm") + " SVM on the " + Cluster + " cluster to the " + rn("dtsvm") + " SVM on the " + Cluster + " cluster",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/svm/peers?svm.name=" + rn("srsvm") + "&peer.svm.name=" + rn("dtsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Clean source SVM",
			input:            ClusterStr + "delete " + rn("srsvm") + " svm",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/svm/svms?name=" + rn("srsvm"), validationFunc: deleteObject},
		},
		{
			name:             "Clean destination SVM",
			input:            ClusterStr + "delete " + rn("dtsvm") + " svm",
			expectedOntapErr: "",
			verifyAPI:        ontapVerifier{api: "api/svm/svms?name=" + rn("dtsvm"), validationFunc: deleteObject},
		},
	}

	cfg, err := config.ReadConfig(ConfigFile)
	if err != nil {
		t.Fatalf("Error parsing the config: %v", err)
	}

	poller := cfg.Pollers[Cluster]
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: poller.InsecureTLS(), // #nosec G402
		},
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			slog.Debug("", slog.String("Input", tt.input))
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if _, err := testAgent.ChatWithResponse(ctx, t, tt.input, tt.expectedOntapErr); err != nil {
				t.Fatalf("Error processing input %q: %v", tt.input, err)
			}
			if tt.verifyAPI.api != "" && !tt.verifyAPI.validationFunc(t, tt.verifyAPI.api, poller, client) {
				t.Errorf("Error while accessing the object via prompt %q", tt.input)
			}
		})
	}
}

func verifySnapMirror(exist bool, expectedPolicyName string, expectedState string, wait bool) func(t *testing.T, api string, poller *config.Poller, client *http.Client) bool {
	return func(t *testing.T, api string, poller *config.Poller, client *http.Client) bool {
		const maxAttempts = 2
		const retryDelay = 5 * time.Second

		type NameData struct {
			Name string `json:"name,omitempty"`
		}
		type SnapMirrorRelationship struct {
			Policy NameData `json:"policy"`
			State  string   `json:"state"`
		}
		type response struct {
			NumRecords int                      `json:"num_records"`
			Records    []SnapMirrorRelationship `json:"records"`
		}

		attempts := 1
		if wait {
			attempts = maxAttempts
		}

		for attempt := range attempts {
			if attempt > 0 {
				time.Sleep(retryDelay)
			}

			var data response
			err := requests.URL("https://"+poller.Addr+"/"+api).
				BasicAuth(poller.Username, poller.Password).
				Client(client).
				ToJSON(&data).
				Fetch(context.Background())
			if err != nil {
				if attempt == attempts-1 {
					t.Errorf("verifySnapMirror: request failed: %v", err)
				}
				continue
			}

			if exist {
				if data.NumRecords != 1 || len(data.Records) != 1 {
					if attempt == attempts-1 {
						t.Errorf("verifySnapMirror: expected 1 record, got num_records=%d records=%d", data.NumRecords, len(data.Records))
					}
					continue
				}

				gotSnapMirror := data.Records[0]
				if gotSnapMirror.Policy.Name != expectedPolicyName {
					if attempt == attempts-1 {
						t.Errorf("verifySnapMirror: expected policy name %s, got %s", expectedPolicyName, gotSnapMirror.Policy.Name)
					}
					continue
				}
				if gotSnapMirror.State != expectedState {
					if attempt == attempts-1 {
						t.Errorf("verifySnapMirror: expected state %s, got %s", expectedState, gotSnapMirror.State)
					}
					continue
				}
			} else if data.NumRecords > 0 {
				if attempt == attempts-1 {
					t.Errorf("verifySnapMirror: expected 0 record, got %d", data.NumRecords)
				}
				continue
			}

			return true
		}

		return false
	}
}
