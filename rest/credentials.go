package rest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/netapp/ontap-mcp/config"
)

// credentialsCache holds cached credentials and their expiration info
type credentialsCache struct {
	username  string
	password  string
	authToken string
	cachedAt  time.Time
	mu        sync.RWMutex
}

// scriptResponse represents the expected YAML output from the credentials script
type scriptResponse struct {
	Password  string `yaml:"password"`
	Username  string `yaml:"username,omitempty"`
	AuthToken string `yaml:"authToken,omitempty"`
}

// ErrCredentials wraps every credentials error. Its text reaches MCP clients, so it never
// includes script output, file contents or paths; details are logged.
var ErrCredentials = errors.New("credentials")

// executeCredentialsScript executes the credentials script and returns the parsed response
func executeCredentialsScript(ctx context.Context, poller *config.Poller) (*scriptResponse, error) {
	if poller.CredentialsScript.Path == "" {
		return nil, fmt.Errorf("%w: credentials_script path is not configured", ErrCredentials)
	}

	// Parse timeout (default 10s)
	timeout := 10 * time.Second
	if poller.CredentialsScript.Timeout != "" {
		var err error
		timeout, err = time.ParseDuration(poller.CredentialsScript.Timeout)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid credentials_script timeout %q", ErrCredentials, poller.CredentialsScript.Timeout)
		}
		if timeout <= 0 {
			return nil, fmt.Errorf("%w: credentials_script timeout must be positive, got %q", ErrCredentials, poller.CredentialsScript.Timeout)
		}
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Build command arguments: script $addr [$username]
	args := []string{poller.Addr}
	if poller.Username != "" {
		args = append(args, poller.Username)
	}

	//nolint:gosec // G204: Script path and args are from trusted config file
	cmd := exec.CommandContext(execCtx, poller.CredentialsScript.Path, args...)
	// A child the script started can keep stdout open after the script ends.
	cmd.WaitDelay = 200 * time.Millisecond

	// Stderr is discarded: scripts may print secrets there.
	var stdout bytes.Buffer
	cmd.Stdout = &stdout

	err := cmd.Run()
	// The script exited 0; only its child still held stdout.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return nil, fmt.Errorf("%w: script stopped: %w", ErrCredentials, ctx.Err())
		case execCtx.Err() != nil:
			return nil, fmt.Errorf("%w: script timed out after %s", ErrCredentials, timeout)
		}
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			// Only "exit status N" or "signal: ...".
			return nil, fmt.Errorf("%w: script failed: %w", ErrCredentials, err)
		}
		slog.Warn("credentials_script could not start",
			slog.String("poller", poller.Name),
			slog.String("path", poller.CredentialsScript.Path),
			slog.Any("error", err))
		return nil, fmt.Errorf("%w: script could not start", ErrCredentials)
	}

	// The YAML error would quote stdout, which holds the password, so it is dropped.
	var response scriptResponse
	if err := yaml.Unmarshal(stdout.Bytes(), &response); err != nil {
		return nil, fmt.Errorf("%w: script output invalid", ErrCredentials)
	}

	if response.Password == "" && response.AuthToken == "" {
		return nil, fmt.Errorf("%w: script returned no password or authToken", ErrCredentials)
	}

	return &response, nil
}

// parseSchedule converts a schedule to a duration. "always", zero and negative return 0,
// as in Harvest; empty or invalid returns 24h.
func parseSchedule(schedule string) time.Duration {
	if strings.EqualFold(schedule, "always") {
		return 0
	}

	duration, err := time.ParseDuration(schedule)
	if err != nil {
		return 24 * time.Hour
	}

	return max(duration, 0)
}

// ValidSchedule reports whether parseSchedule understands schedule rather than falling back to 24h.
func ValidSchedule(schedule string) bool {
	if schedule == "" || strings.EqualFold(schedule, "always") {
		return true
	}
	_, err := time.ParseDuration(schedule)
	return err == nil
}

// shouldRefreshCredentials determines if cached credentials should be refreshed
func (c *credentialsCache) shouldRefreshCredentials(schedule time.Duration) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	// If schedule is 0 (always), always refresh
	if schedule == 0 {
		return true
	}

	// If cache is empty, refresh
	if c.cachedAt.IsZero() {
		return true
	}

	// Check if cache has expired
	return time.Since(c.cachedAt) >= schedule
}

func (c *credentialsCache) updateCache(username, password, authToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.username = username
	c.password = password
	c.authToken = authToken
	c.cachedAt = time.Now()
}

// clearIf forces the next request to fetch credentials again, unless another request
// has already replaced the rejected credentials.
func (c *credentialsCache) clearIf(rejected credentials) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.username == rejected.Username && c.password == rejected.Password && c.authToken == rejected.AuthToken {
		c.cachedAt = time.Time{}
	}
}

// getCredentials returns cached credentials
func (c *credentialsCache) getCredentials() credentials {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return credentials{
		Username:  c.username,
		Password:  c.password,
		AuthToken: c.authToken,
	}
}

// loadCredentialsFile loads credentials from a YAML file
func loadCredentialsFile(filePath string, pollerName string) (string, string, error) {
	if filePath == "" {
		return "", "", fmt.Errorf("%w: credentials_file path is empty", ErrCredentials)
	}

	contents, err := os.ReadFile(filePath)
	if err != nil {
		slog.Warn("credentials_file unreadable", slog.String("poller", pollerName), slog.String("path", filePath), slog.Any("error", err))
		return "", "", fmt.Errorf("%w: file unreadable", ErrCredentials)
	}

	// The YAML error would quote the file contents, which hold passwords, so it is dropped.
	var cfg config.ONTAP
	if err := yaml.Unmarshal(contents, &cfg); err != nil {
		slog.Warn("credentials_file invalid", slog.String("poller", pollerName), slog.String("path", filePath))
		return "", "", fmt.Errorf("%w: file invalid", ErrCredentials)
	}

	poller, ok := cfg.Pollers[pollerName]
	if !ok || poller == nil {
		return "", "", fmt.Errorf("%w: poller %q not found in file", ErrCredentials, pollerName)
	}

	// Return the credentials
	return poller.Username, poller.Password, nil
}
