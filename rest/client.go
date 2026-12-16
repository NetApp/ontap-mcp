package rest

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // using sha1 for a hash, not a security risk
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/netapp/ontap-mcp/version"

	"github.com/carlmjohnson/requests"
	"github.com/netapp/ontap-mcp/config"
	"github.com/netapp/ontap-mcp/ontap"
)

type Client struct {
	poller          *config.Poller
	httpClient      *http.Client
	credCache       credentialsCache
	initOnce        sync.Once
	tagEnabled      bool
	tagDue          atomic.Bool
	remote          atomic.Pointer[ontap.Remote]
	jobPollInterval time.Duration
}

// credentials holds authentication information
type credentials struct {
	Username  string
	Password  string
	AuthToken string
}

func (c *Client) handleJob(ctx context.Context, statusCode int, buf *bytes.Buffer) error {
	if err := c.checkStatus(statusCode); err != nil {
		return err
	}
	if statusCode != http.StatusAccepted {
		return nil
	}

	var pj ontap.PostJob
	if err := json.Unmarshal(buf.Bytes(), &pj); err != nil {
		return fmt.Errorf("failed to decode async job response: %w", err)
	}
	if strings.TrimSpace(pj.Job.UUID) == "" {
		return errors.New("async job response is missing job UUID")
	}

	return c.waitForJob(ctx, `/api/cluster/jobs/`+pj.Job.UUID, 3*time.Minute)
}

//nolint:unparam
func (c *Client) waitForJob(ctx context.Context, jobLocation string, duration time.Duration) error {
	var jr ontap.JobResponse

	pollInterval := c.jobPollInterval
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	builder := c.baseRequestBuilder(jobLocation, nil, nil).
		ToJSON(&jr)

	err := c.buildAndExecuteRequest(ctx, builder)

	if err != nil {
		return err
	}

	// If the job state is success or failure, return
	// otherwise keep trying
	// queued, running, paused
	handleJob := func(jobResponse ontap.JobResponse) (bool, error) {
		switch jobResponse.State {
		case "success":
			return true, nil
		case "failure":
			if jobResponse.Error != nil {
				return true, fmt.Errorf("job failed code=%s msg=%s", jobResponse.Error.Code, jobResponse.Error.Message)
			}
			return true, fmt.Errorf("job failed code=%d msg=%s", jobResponse.Code, jobResponse.Message)
		}
		return false, nil
	}

	done, err := handleJob(jr)
	if err != nil {
		return err
	}
	if done {
		return nil
	}

	for {
		select {
		case <-ticker.C:
			err = c.buildAndExecuteRequest(ctx, builder)
			if err != nil {
				return err
			}
			done2, err2 := handleJob(jr)
			if err2 != nil {
				return err2
			}
			if done2 {
				return nil
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *Client) checkStatus(statusCode int) error {
	if statusCode != http.StatusOK && statusCode != http.StatusCreated && statusCode != http.StatusAccepted {
		return fmt.Errorf("failed to finish the job, unexpected status code: %d", statusCode)
	}

	return nil
}

func ontapValidator(response *http.Response) error {
	if response.StatusCode >= http.StatusBadRequest {
		var ontapErr ontap.ClusterError
		// Error bodies are often empty or HTML (e.g. on 401), so a decode failure
		// must not hide the status code.
		_ = requests.ToJSON(&ontapErr)(response)
		ontapErr.StatusCode = response.StatusCode
		return ontapErr
	}
	return nil
}

func (c *Client) newClient() *http.Client {
	// Bound connect and handshake: client_timeout also covers long paginated reads.
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: c.poller.InsecureTLS(), //nolint:gosec
		},
	}

	return &http.Client{
		Transport: transport,
		Timeout:   c.poller.Timeout(),
	}
}

func New(p *config.Poller) *Client {
	return &Client{
		poller:     p,
		httpClient: nil,
		tagEnabled: true,
	}
}

// NewWithClient creates a new Client with a custom HTTP client for testing.
// It never sends the ONTAP-MCP version tag.
func NewWithClient(p *config.Poller, aClient *http.Client) *Client {
	return &Client{
		poller:     p,
		httpClient: aClient,
	}
}

// getHTTPClient returns the custom client if set, otherwise creates the default client once.
// It makes no network calls.
func (c *Client) getHTTPClient() *http.Client {
	c.initOnce.Do(func() {
		if c.httpClient == nil {
			c.httpClient = c.newClient()
		}
	})
	return c.httpClient
}

// RequestTag marks the ONTAP-MCP version tag as due; the next request on this client sends it.
func (c *Client) RequestTag() {
	if c.tagEnabled {
		c.tagDue.Store(true)
	}
}

func (c *Client) GetClusterInfo(ctx context.Context) (ontap.Remote, error) {
	var cluster ontap.Cluster

	builder := c.baseRequestBuilder("/api/cluster?fields=*", nil, nil).
		ToJSON(&cluster)

	// Tag after storing the remote, so the tag doesn't fetch it again.
	err := c.execute(ctx, builder)
	if err != nil {
		return ontap.Remote{}, err
	}

	r := ontap.Remote{
		Name:            cluster.Name,
		UUID:            cluster.UUID,
		Version:         cluster.Version,
		IsSanOptimized:  cluster.SanOptimized,
		IsDisaggregated: cluster.Disaggregated,
		IsClustered:     true,
		HasREST:         true,
		Model:           ontap.CDOT,
	}

	if r.IsDisaggregated && r.IsSanOptimized {
		r.Model = ontap.ASAr2
	} else if r.IsDisaggregated && !r.IsSanOptimized {
		r.Model = ontap.AFX
	}

	c.remote.Store(&r)
	c.sendDueTag(ctx)

	return r, nil
}

// sendDueTag sends the version tag if RequestTag marked it due; failures are only logged.
func (c *Client) sendDueTag(ctx context.Context) {
	if !c.tagDue.Swap(false) {
		return
	}
	remote := c.remote.Load()
	if remote == nil {
		r, err := c.GetClusterInfo(ctx)
		if err != nil {
			return
		}
		remote = &r
	}
	if err := c.sendMcpVersion(ctx, *remote); err != nil {
		slog.Debug("failed to send mcp version", slog.String("cluster", c.poller.Name), slog.Any("error", err))
	}
}

// baseRequestBuilder creates a request builder with common configuration:
// - Base URL with poller address
// - HTTP client
// - Response headers copying
// - Status code validator
// - ONTAP error validator
func (c *Client) baseRequestBuilder(endpoint string, statusCode *int, responseHeaders http.Header) *requests.Builder {
	aClient := c.getHTTPClient()
	builder := requests.
		URL(`https://` + c.poller.Addr + endpoint).
		Client(aClient)

	if responseHeaders != nil {
		builder = builder.CopyHeaders(responseHeaders)
	}

	return builder.
		AddValidator(func(response *http.Response) error {
			if statusCode != nil {
				*statusCode = response.StatusCode
			}
			return nil
		}).
		UserAgent("ontap-mcp/" + version.Info()).
		AddValidator(ontapValidator)
}

// buildAndExecuteRequest is a helper method that handles the common pattern of:
// 1. Getting authentication credentials
// 2. Building a request with authentication
// 3. Executing the request
func (c *Client) buildAndExecuteRequest(ctx context.Context, builder *requests.Builder) error {
	err := c.execute(ctx, builder)

	// Tag only if ONTAP answered and the login worked; ASUP counts error responses too.
	var ce ontap.ClusterError
	if err == nil || (errors.As(err, &ce) && ce.StatusCode != http.StatusUnauthorized) {
		c.sendDueTag(ctx)
	}

	return err
}

// execute authenticates and sends the request, without sending the version tag.
func (c *Client) execute(ctx context.Context, builder *requests.Builder) error {
	creds, cached, err := c.getAuth(ctx)
	if err != nil {
		return err
	}

	err = fetch(ctx, builder, creds)
	if !isUnauthorized(err) || c.poller.CredentialsScript.Path == "" {
		return err
	}
	c.credCache.clearIf(creds)

	// Retry once, only when cached credentials were rejected and newer ones exist: resending
	// rejected or just-fetched credentials is another failed login and can lock the account.
	if !cached {
		return err
	}
	fresh, _, ferr := c.getAuth(ctx) // reuses credentials another request already refreshed
	if ferr != nil {
		return ferr
	}
	if fresh == creds {
		c.credCache.clearIf(creds)
		return err
	}
	err = fetch(ctx, builder, fresh)
	if isUnauthorized(err) {
		c.credCache.clearIf(fresh)
	}
	return err
}

func fetch(ctx context.Context, builder *requests.Builder, creds credentials) error {
	if creds.AuthToken != "" {
		return builder.Bearer(creds.AuthToken).Fetch(ctx)
	}
	return builder.BasicAuth(creds.Username, creds.Password).Fetch(ctx)
}

func isUnauthorized(err error) bool {
	var ce ontap.ClusterError
	return errors.As(err, &ce) && ce.StatusCode == http.StatusUnauthorized
}

// getAuth returns the appropriate authentication credentials and whether they came
// from the script cache.
// Priority: credentials_script > credentials_file > inline config
func (c *Client) getAuth(ctx context.Context) (credentials, bool, error) {
	// If credentials_script is configured, use it
	if c.poller.CredentialsScript.Path != "" {
		return c.getScriptCredentials(ctx)
	}

	// If credentials_file is configured, use it
	if c.poller.CredentialsFile != "" {
		creds, err := c.getFileCredentials()
		return creds, false, err
	}

	// Use inline config credentials
	return credentials{
		Username:  c.poller.Username,
		Password:  c.poller.Password,
		AuthToken: "",
	}, false, nil
}

// getFileCredentials fetches credentials from the configured file
func (c *Client) getFileCredentials() (credentials, error) {
	username, password, err := loadCredentialsFile(c.poller.CredentialsFile, c.poller.Name)
	if err != nil {
		return credentials{}, err
	}

	// If username is not in the file, use the one from the main config
	if username == "" && c.poller.Username != "" {
		username = c.poller.Username
	}

	return credentials{
		Username:  username,
		Password:  password,
		AuthToken: "",
	}, nil
}

// getScriptCredentials fetches credentials from the configured script. The bool reports
// whether they came from the cache.
func (c *Client) getScriptCredentials(ctx context.Context) (credentials, bool, error) {
	schedule := parseSchedule(c.poller.CredentialsScript.Schedule)

	// Check if we need to refresh credentials
	if !c.credCache.shouldRefreshCredentials(schedule) {
		return c.credCache.getCredentials(), true, nil
	}

	// Execute the script to get new credentials
	response, err := executeCredentialsScript(ctx, c.poller)
	if err != nil {
		return credentials{}, false, err
	}

	// Determine username: use script response if provided, otherwise use config
	username := response.Username
	if username == "" && c.poller.Username != "" {
		username = c.poller.Username
	}

	// Update cache
	c.credCache.updateCache(username, response.Password, response.AuthToken)

	return credentials{
		Username:  username,
		Password:  response.Password,
		AuthToken: response.AuthToken,
	}, false, nil
}

// supportsMcpTag reports whether v is ONTAP 9.11.1 or later.
func supportsMcpTag(v ontap.Version) bool {
	return slices.Compare([]int{v.Generation, v.Major, v.Minor}, []int{9, 11, 1}) >= 0
}

// sendMcpVersion sends an ontapMcpTag to clusters running ONTAP 9.11.1 or later
// to indicate that ONTAP-MCP is running.
func (c *Client) sendMcpVersion(ctx context.Context, remote ontap.Remote) error {
	if !remote.HasREST || !supportsMcpTag(remote.Version) {
		return nil
	}

	// Send the ontapMcpTag to the ONTAP cluster including the OS name, sha1(hostname), and ONTAP-MCP version
	osName := runtime.GOOS
	hostname, _ := os.Hostname()
	sha1Hostname := sha1Sum(hostname)

	fields := []string{osName, sha1Hostname, version.VERSION}

	u := `/api/cluster?ignore_unknown_fields=true&fields=` + "ontapMcpTag," + strings.Join(fields, ",")

	builder := c.baseRequestBuilder(u, nil, nil)
	return c.buildAndExecuteRequest(ctx, builder)
}

func sha1Sum(s string) string {
	hash := sha1.New() //nolint:gosec // using sha1 for a hash, not a security risk
	hash.Write([]byte(s))
	return hex.EncodeToString(hash.Sum(nil))
}

type paginatedResponse struct {
	Records    []json.RawMessage `json:"records"`
	NumRecords int               `json:"num_records"`
	Links      *struct {
		Next *struct {
			Href string `json:"href"`
		} `json:"next"`
	} `json:"_links"`
}

const defaultPageSize = 500

func (c *Client) GenericGet(ctx context.Context, path string, params url.Values, maxRecords int) (json.RawMessage, error) {
	pageSize := defaultPageSize
	if maxRecords > 0 && maxRecords < pageSize {
		pageSize = maxRecords
	}

	if params == nil {
		params = url.Values{}
	}
	if params.Get("max_records") == "" {
		params.Set("max_records", strconv.Itoa(pageSize))
	}

	nextURL := "/api" + path
	if len(params) > 0 {
		nextURL += "?" + params.Encode()
	}

	var allRecords []json.RawMessage
	prevURL := ""

	for {
		var buf bytes.Buffer
		builder := c.baseRequestBuilder(nextURL, nil, nil).
			ToBytesBuffer(&buf)
		if err := c.buildAndExecuteRequest(ctx, builder); err != nil {
			return nil, err
		}

		var page paginatedResponse
		if err := json.Unmarshal(buf.Bytes(), &page); err != nil {
			return nil, fmt.Errorf("failed to decode ONTAP response from %s: %w", nextURL, err)
		}
		if page.Records == nil {
			return buf.Bytes(), nil
		}

		allRecords = append(allRecords, page.Records...)

		if maxRecords > 0 && len(allRecords) >= maxRecords {
			allRecords = allRecords[:maxRecords]
			break
		}

		if page.Links == nil || page.Links.Next == nil || page.Links.Next.Href == "" {
			break
		}

		nextURL = page.Links.Next.Href
		if !strings.HasPrefix(nextURL, "/api") {
			nextURL = "/api" + nextURL
		}
		if nextURL == prevURL {
			break
		}
		prevURL = nextURL
	}

	result := struct {
		Records    []json.RawMessage `json:"records"`
		NumRecords int               `json:"num_records"`
	}{
		Records:    allRecords,
		NumRecords: len(allRecords),
	}
	return json.Marshal(result)
}

func (c *Client) FetchSwagger() ([]byte, error) {
	var buf bytes.Buffer
	builder := c.baseRequestBuilder("/docs/api/swagger.yaml", nil, nil).
		ToBytesBuffer(&buf)
	if err := c.buildAndExecuteRequest(context.Background(), builder); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
