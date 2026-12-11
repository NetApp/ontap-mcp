package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/netapp/ontap-mcp/assert"
	"github.com/netapp/ontap-mcp/config"
	"github.com/netapp/ontap-mcp/tool"
)

func TestToolCallsSendVersionTag(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		wantTags int32
	}{
		{"cluster answers", http.StatusOK, 2},
		{"login rejected", http.StatusUnauthorized, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tags atomic.Int32
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case tt.status != http.StatusOK:
					w.WriteHeader(tt.status)
				case strings.HasPrefix(r.URL.Query().Get("fields"), "ontapMcpTag"):
					tags.Add(1)
					_, _ = io.WriteString(w, `{}`)
				case r.URL.Path == "/api/cluster":
					_, _ = io.WriteString(w, listCDOT)
				default:
					_, _ = io.WriteString(w, `{"num_records":0,"records":[]}`)
				}
			}))
			t.Cleanup(ts.Close)

			pollers := map[string]*config.Poller{"c1": {Name: "c1", Addr: ts.Listener.Addr().String(),
				Username: "u", Password: "p", UseInsecureTLS: new(true)}}
			app, err := NewApp(&config.ONTAP{Pollers: pollers, PollersOrdered: []string{"c1"}}, Options{}, slog.New(slog.DiscardHandler))
			assert.Nil(t, err)

			for range 2 {
				_, _, _ = app.OntapGet(context.Background(), nil, tool.OntapGetParams{Cluster: "c1", Path: "/storage/volumes"})
			}
			assert.Equal(t, tags.Load(), tt.wantTags)
		})
	}
}
