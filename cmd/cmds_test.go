package cmd

import (
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/netapp/ontap-mcp/assert"
)

func parseStart(t *testing.T, args []string) (*CLI, error) {
	t.Helper()
	cli := &CLI{}
	parser, err := kong.New(cli, kong.Vars{"version": "test"})
	assert.Nil(t, err)
	_, err = parser.Parse(args)
	return cli, err
}

func TestStartCmdStateless(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "default is stateless", args: []string{"start"}, want: true},
		{name: "explicit flag", args: []string{"start", "--stateless"}, want: true},
		{name: "stateful opt-in", args: []string{"start", "--stateless=false"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, err := parseStart(t, tt.args)
			assert.Nil(t, err)
			assert.Equal(t, cli.Start.serverOptions(cli.ToolMode).Stateless, tt.want)
		})
	}
}

func TestStartCmdSessionTimeout(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    time.Duration
		wantErr string
	}{
		{name: "default is 24h", args: []string{"start", "--stateless=false"}, want: 24 * time.Hour},
		{name: "flag overrides default", args: []string{"start", "--stateless=false", "--session-timeout", "10m"}, want: 10 * time.Minute},
		{name: "flag before --stateless=false", args: []string{"start", "--session-timeout", "10m", "--stateless=false"}, want: 10 * time.Minute},
		{name: "zero disables", args: []string{"start", "--stateless=false", "--session-timeout", "0"}, want: 0},
		{name: "rejected in default stateless mode", args: []string{"start", "--session-timeout", "10m"}, wantErr: "--session-timeout requires --stateless=false"},
		{name: "zero rejected in default stateless mode", args: []string{"start", "--session-timeout", "0"}, wantErr: "--session-timeout requires --stateless=false"},
		{name: "rejected with explicit --stateless", args: []string{"start", "--stateless", "--session-timeout", "10m"}, wantErr: "--session-timeout requires --stateless=false"},
		{name: "negative is rejected", args: []string{"start", "--stateless=false", "--session-timeout=-5m"}, wantErr: "--session-timeout must be 0 (disabled) or positive"},
		{name: "negative is rejected in default mode", args: []string{"start", "--session-timeout=-5m"}, wantErr: "--session-timeout must be 0 (disabled) or positive"},
		{name: "invalid is rejected", args: []string{"start", "--stateless=false", "--session-timeout", "soon"}, wantErr: "invalid duration"},
		{name: "empty is rejected", args: []string{"start", "--stateless=false", "--session-timeout="}, wantErr: "invalid duration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, err := parseStart(t, tt.args)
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

func TestStartCmdListOptions(t *testing.T) {
	tests := []struct {
		name            string
		args            []string
		wantDeadline    time.Duration
		wantConcurrency int
		wantErr         string
	}{
		{name: "defaults", args: []string{"start"}, wantDeadline: 20 * time.Second, wantConcurrency: 50},
		{name: "flags override defaults", args: []string{"start", "--list-deadline", "45s", "--list-concurrency", "1"}, wantDeadline: 45 * time.Second, wantConcurrency: 1},
		{name: "zero deadline is rejected", args: []string{"start", "--list-deadline", "0"}, wantErr: "--list-deadline"},
		{name: "zero concurrency is rejected", args: []string{"start", "--list-concurrency", "0"}, wantErr: "--list-concurrency"},
		{name: "negative deadline is rejected", args: []string{"start", "--list-deadline=-1s"}, wantErr: "--list-deadline"},
		{name: "negative concurrency is rejected", args: []string{"start", "--list-concurrency=-1"}, wantErr: "--list-concurrency"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, err := parseStart(t, tt.args)
			if tt.wantErr != "" {
				assert.NotNil(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			assert.Nil(t, err)
			opts := cli.Start.serverOptions(cli.ToolMode)
			assert.Equal(t, opts.ListDeadline, tt.wantDeadline)
			assert.Equal(t, opts.ListConcurrency, tt.wantConcurrency)
		})
	}
}
