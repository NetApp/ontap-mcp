package cmd

import (
	"strings"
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
		{name: "zero disables", args: []string{"start", "--stateless=false", "--session-timeout", "0"}, want: 0},
		{name: "negative is rejected", args: []string{"start", "--stateless=false", "--session-timeout=-5m"}, wantErr: "--session-timeout must be 0 (disabled) or positive"},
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

func TestStartCmdValidate(t *testing.T) {
	tests := []struct {
		name        string
		deadline    time.Duration
		concurrency int
		wantErr     string
	}{
		{"defaults", 20 * time.Second, 50, ""},
		{"zero deadline", 0, 50, "--list-deadline"},
		{"negative deadline", -time.Second, 50, "--list-deadline"},
		{"zero concurrency", 10 * time.Second, 0, "--list-concurrency"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (&StartCmd{ListDeadline: tt.deadline, ListConcurrency: tt.concurrency}).Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Validate() = %v, want an error mentioning %s", err, tt.wantErr)
			}
		})
	}
}
