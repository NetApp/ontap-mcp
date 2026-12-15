package ontap

import (
	"net/http"
	"testing"

	"github.com/netapp/ontap-mcp/assert"
)

func TestClusterErrorError(t *testing.T) {
	tests := []struct {
		name string
		err  ClusterError
		want string
	}{
		{"empty body", ClusterError{StatusCode: http.StatusUnauthorized}, "HTTP 401"},
		{"code without message", ClusterError{StatusCode: http.StatusBadRequest, Err: OErr{Code: "262179"}}, "HTTP 400 code: 262179"},
		{"ontap message", ClusterError{StatusCode: http.StatusNotFound, Err: OErr{Message: "API not found", Code: "3"}}, "message: API not found code: 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.err.Error(), tt.want)
		})
	}
}
