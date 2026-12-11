package cmd

import (
	"strings"
	"testing"
	"time"
)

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
