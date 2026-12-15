package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/netapp/ontap-mcp/config"
	"github.com/netapp/ontap-mcp/tool"
)

type validationRoundTripFunc func(*http.Request) (*http.Response, error)

func (f validationRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestNewValidateReplication(t *testing.T) {
	tests := []struct {
		name    string
		params  tool.ValidateReplicationParams
		wantErr string
	}{
		{name: "missing source", params: tool.ValidateReplicationParams{DestinationCluster: "b"}, wantErr: "source_cluster_name is required"},
		{name: "missing destination", params: tool.ValidateReplicationParams{SourceCluster: "a"}, wantErr: "destination_cluster_name is required"},
		{name: "same cluster without endpoints", params: tool.ValidateReplicationParams{SourceCluster: "A", DestinationCluster: "a"}, wantErr: "requires source_svm/destination_svm or source.path/destination.path"},
		{name: "only source SVM", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourceSVM: "svm-a"}, wantErr: "must be provided together"},
		{name: "only destination SVM", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", DestinationSVM: "svm-b"}, wantErr: "must be provided together"},
		{name: "clusters only", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b"}},
		{name: "paired SVMs", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourceSVM: "svm-a", DestinationSVM: "svm-b"}},
		{name: "same cluster with paired SVMs", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "a", SourceSVM: "svm-a", DestinationSVM: "svm-b"}},
		{name: "paired volume paths", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourcePath: "svm-a:vol-a", DestinationPath: "svm-b:vol-b"}},
		{name: "unpaired paths", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourcePath: "svm-a:vol-a"}, wantErr: "must be provided together"},
		{name: "invalid path", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourcePath: "vol-a", DestinationPath: "svm-b:vol-b"}, wantErr: "formats <svm>:<volume>"},
		{name: "SVM DR paths", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourcePath: "svm-a:", DestinationPath: "svm-b:"}},
		{name: "consistency group paths", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourcePath: "svm-a:/cg/cg1", DestinationPath: "svm-b:/cg/cg1_dst"}},
		{name: "S3 bucket paths", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourcePath: "svm-a:/bucket/b1", DestinationPath: "svm-b:/bucket/b1-dr"}},
		{name: "mixed endpoint kinds", params: tool.ValidateReplicationParams{SourceCluster: "a", DestinationCluster: "b", SourcePath: "svm-a:vol-a", DestinationPath: "svm-b:"}, wantErr: "source.path is a volume endpoint but destination.path is a svm endpoint"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := newValidateReplication(test.params)
			if test.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("error = %v, want error containing %q", err, test.wantErr)
			}
		})
	}
}

func TestParseReplicationPath(t *testing.T) {
	tests := []struct {
		path     string
		wantSVM  string
		wantKind endpointKind
		wantName string
		wantPath string
		wantErr  bool
	}{
		{path: "vs1:vol1", wantSVM: "vs1", wantKind: endpointVolume, wantName: "vol1", wantPath: "vs1:vol1"},
		{path: " vs1 : vol1 ", wantSVM: "vs1", wantKind: endpointVolume, wantName: "vol1", wantPath: "vs1:vol1"},
		{path: "vs1:", wantSVM: "vs1", wantKind: endpointSVM, wantPath: "vs1:"},
		{path: "vs1:/cg/cg1", wantSVM: "vs1", wantKind: endpointConsistencyGroup, wantName: "cg1", wantPath: "vs1:/cg/cg1"},
		{path: "vs1:/bucket/bucket-1", wantSVM: "vs1", wantKind: endpointBucket, wantName: "bucket-1", wantPath: "vs1:/bucket/bucket-1"},
		{path: "vol1", wantErr: true},
		{path: ":vol1", wantErr: true},
		{path: "vs1:vol:1", wantErr: true},
		{path: "vs1:/cg/", wantErr: true},
		{path: "vs1:/cg/a/b", wantErr: true},
		{path: "vs1:/bucket/", wantErr: true},
		{path: "vs1:/other/x", wantErr: true},
		{path: "vs1:dir/vol", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			got, err := parseReplicationPath(test.path, "source.path")
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseReplicationPath(%q) = %+v, want error", test.path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseReplicationPath(%q) error = %v", test.path, err)
			}
			if got.svm != test.wantSVM || got.kind != test.wantKind || got.name != test.wantName || got.path() != test.wantPath {
				t.Fatalf("parseReplicationPath(%q) = %+v (path %q), want svm=%q kind=%q name=%q path=%q",
					test.path, got, got.path(), test.wantSVM, test.wantKind, test.wantName, test.wantPath)
			}
		})
	}
}

func TestValidateReplicationSuccess(t *testing.T) {
	app := newReplicationTestApp(t, false)
	result, response, err := app.ValidateReplication(context.Background(), nil, tool.ValidateReplicationParams{
		SourceCluster:      "source",
		DestinationCluster: "destination",
		SourceSVM:          "svm-source",
		DestinationSVM:     "svm-destination",
	})
	if err != nil {
		t.Fatalf("ValidateReplication() error = %v", err)
	}
	if result != nil {
		t.Fatalf("ValidateReplication() MCP result = %#v, want nil", result)
	}
	if !response.CanReplicate {
		t.Fatalf("CanReplicate = false; missing prerequisites: %v", response.MissingPrerequisites)
	}
	if len(response.Checks) != 11 {
		t.Fatalf("got %d checks, want 11", len(response.Checks))
	}
	if len(response.MissingPrerequisites) != 0 {
		t.Fatalf("missing prerequisites = %v, want none", response.MissingPrerequisites)
	}
}

func TestValidateReplicationUsesLocalClusterPeerNamesForSVMPeerLookups(t *testing.T) {
	peerNames := make(map[string]string)
	transport := validationRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet {
			t.Fatalf("method = %s, want GET", request.Method)
		}
		source := request.URL.Host == "source.test"
		var body string
		switch request.URL.Path {
		case "/api/cluster/peers":
			if source {
				body = `{"records":[{"name":"destination-peer-alias","uuid":"peer-1","status":{"state":"available"}}],"num_records":1}`
			} else {
				body = `{"records":[{"name":"source-peer-alias","uuid":"peer-2","status":{"state":"available"}}],"num_records":1}`
			}
		case "/api/svm/peers":
			peerNames[request.URL.Host] = request.URL.Query().Get("peer.cluster.name")
			body = `{"records":[{"uuid":"svm-peer-1","state":"peered","applications":["snapmirror"]}],"num_records":1}`
		default:
			body = replicationFixture(request.URL.Path, source, false)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	cfg := &config.ONTAP{Pollers: map[string]*config.Poller{
		"source":      {Addr: "source.test", Name: "source"},
		"destination": {Addr: "destination.test", Name: "destination"},
	}}
	app, err := NewApp(cfg, Options{TestHTTPClient: &http.Client{Transport: transport}}, slog.Default())
	if err != nil {
		t.Fatalf("NewApp() error = %v", err)
	}

	_, response, err := app.ValidateReplication(context.Background(), nil, tool.ValidateReplicationParams{
		SourceCluster:      "source",
		DestinationCluster: "destination",
		SourceSVM:          "svm-source",
		DestinationSVM:     "svm-destination",
	})
	if err != nil {
		t.Fatalf("ValidateReplication() error = %v", err)
	}
	if !response.CanReplicate {
		t.Fatalf("CanReplicate = false; missing prerequisites: %v", response.MissingPrerequisites)
	}
	if got, want := peerNames["source.test"], "destination-peer-alias"; got != want {
		t.Errorf("source SVM peer cluster name = %q, want local cluster-peer name %q", got, want)
	}
	if got, want := peerNames["destination.test"], "source-peer-alias"; got != want {
		t.Errorf("destination SVM peer cluster name = %q, want local cluster-peer name %q", got, want)
	}
}

func TestValidateReplicationAggregatesFailures(t *testing.T) {
	app := newReplicationTestApp(t, true)
	_, response, err := app.ValidateReplication(context.Background(), nil, tool.ValidateReplicationParams{
		SourceCluster:      "source",
		DestinationCluster: "destination",
	})
	if err != nil {
		t.Fatalf("ValidateReplication() error = %v", err)
	}
	if response.CanReplicate {
		t.Fatal("CanReplicate = true, want false")
	}
	if len(response.MissingPrerequisites) != 5 {
		t.Fatalf("got %d missing prerequisites, want 5: %v", len(response.MissingPrerequisites), response.MissingPrerequisites)
	}
	for _, want := range []string{"no intercluster LIFs", "not enabled and up", "no cluster peer relationship", "not supported"} {
		if !strings.Contains(response.Message, want) {
			t.Errorf("message %q does not contain %q", response.Message, want)
		}
	}
}

func newReplicationTestApp(t *testing.T, failing bool) *App {
	t.Helper()
	transport := validationRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet {
			t.Fatalf("method = %s, want GET", request.Method)
		}
		source := request.URL.Host == "source.test"
		body := replicationFixture(request.URL.Path, source, failing)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	cfg := &config.ONTAP{Pollers: map[string]*config.Poller{
		"source":      {Addr: "source.test", Name: "source"},
		"destination": {Addr: "destination.test", Name: "destination"},
	}}
	app, err := NewApp(cfg, Options{TestHTTPClient: &http.Client{Transport: transport}}, slog.Default())
	if err != nil {
		t.Fatalf("NewApp() error = %v", err)
	}
	return app
}

func replicationFixture(path string, source, failing bool) string {
	clusterName := "destination-real"
	version := `"generation":9,"major":15,"minor":1`
	if source {
		clusterName = "source-real"
		version = `"generation":9,"major":16,"minor":1`
	}
	if failing {
		if source {
			version = `"generation":9,"major":19,"minor":1`
		} else {
			version = `"generation":9,"major":5,"minor":0`
		}
	}

	switch path {
	case "/api/cluster":
		return `{"name":"` + clusterName + `","version":{` + version + `}}`
	case "/api/svm/svms":
		return `{"records":[{"name":"svm"}],"num_records":1}`
	case "/api/network/ip/interfaces":
		if failing && source {
			return `{"records":[],"num_records":0}`
		}
		if failing {
			return `{"records":[{"name":"icl1","enabled":true,"state":"down"}],"num_records":1}`
		}
		return `{"records":[{"name":"icl1","enabled":true,"state":"up"}],"num_records":1}`
	case "/api/cluster/peers":
		if failing {
			return `{"records":[],"num_records":0}`
		}
		return `{"records":[{"name":"peer","uuid":"peer-1","status":{"state":"available"}}],"num_records":1}`
	case "/api/svm/peers":
		return `{"records":[{"uuid":"svm-peer-1","state":"peered","applications":["snapmirror"]}],"num_records":1}`
	default:
		return `{"records":[],"num_records":0}`
	}
}
