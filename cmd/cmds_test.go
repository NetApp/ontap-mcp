package cmd

import (
	"os"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/netapp/ontap-mcp/assert"
)

func TestStartCmdSessionTimeout(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     string
		want    time.Duration
		wantErr string
	}{
		{name: "default is 24h", args: []string{"start"}, want: 24 * time.Hour},
		{name: "flag overrides default", args: []string{"start", "--session-timeout", "10m"}, want: 10 * time.Minute},
		{name: "env overrides default", args: []string{"start"}, env: "1h", want: time.Hour},
		{name: "zero disables", args: []string{"start", "--session-timeout", "0"}, want: 0},
		{name: "negative flag is rejected", args: []string{"start", "--session-timeout=-5m"}, wantErr: "--session-timeout must be 0 (disabled) or positive"},
		{name: "negative env is rejected", args: []string{"start"}, env: "-5m", wantErr: "--session-timeout must be 0 (disabled) or positive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ONTAP_MCP_SESSION_TIMEOUT", tt.env)
			if tt.env == "" {
				_ = os.Unsetenv("ONTAP_MCP_SESSION_TIMEOUT")
			}
			cli := &CLI{}
			parser, err := kong.New(cli, kong.Vars{"version": "test"})
			assert.Nil(t, err)

			_, err = parser.Parse(tt.args)
			if tt.wantErr != "" {
				assert.NotNil(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			assert.Nil(t, err)
			assert.Equal(t, cli.Start.serverOptions(cli.ToolMode).SessionTimeout, tt.want)
		})
	}
}
