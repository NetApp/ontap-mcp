package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/netapp/ontap-mcp/catalog"
	"github.com/netapp/ontap-mcp/config"
	"github.com/netapp/ontap-mcp/delegated"
	"github.com/netapp/ontap-mcp/descriptions"
	"github.com/netapp/ontap-mcp/ontap"
	"github.com/netapp/ontap-mcp/rest"
	"github.com/netapp/ontap-mcp/server/lock"
	"github.com/netapp/ontap-mcp/tool"
	"github.com/netapp/ontap-mcp/version"
	"golang.org/x/sync/singleflight"
)

type Options struct {
	Host           string
	InspectTraffic bool
	IsTest         bool
	Port           int
	ReadOnly       bool
	Stateless      bool
	JSONResponse   bool
	SessionTimeout time.Duration
	ToolMode       string
	TestHTTPClient *http.Client // Optional HTTP client for testing
}

type App struct {
	logger         *slog.Logger
	cfg            *config.ONTAP
	options        Options
	locks          *lock.Map
	catalog        catalog.APICatalog
	catalogVersion string
	jwksURI        string
	algOverride    []string
	scope          string
	oauthEnabled   bool
	audience       string
	issuer         string
	jwksMu         sync.RWMutex
	jwksKeys       map[string]any
	derivedAlgs    map[string]bool
	keyAlg         map[string]string
	jwksFetched    time.Time
	jwksRefresh    singleflight.Group
	httpClient     *http.Client
	versionCache   sync.Map
	clusterIndex   map[string]string // lowercase name → canonical config name
	certFile       string
	keyFile        string
	exchanger      *delegated.Exchanger // non-nil when any poller uses auth_mode: delegated
}

type cachedVersion struct {
	remote  ontap.Remote
	fetched time.Time
}

const versionCacheTTL = 24 * time.Hour
const jwksCacheTTL = 5 * time.Minute

type jwksResponse struct {
	Keys []jwkKey `json:"keys"`
}

type OIDCConfig struct {
	Issuer        string `json:"issuer"`
	JwksURI       string `json:"jwks_uri"`
	TokenEndpoint string `json:"token_endpoint"`
}

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func NewApp(cfg *config.ONTAP, o Options, logger *slog.Logger) (*App, error) {
	var err error
	index := make(map[string]string, len(cfg.Pollers))
	for name := range cfg.Pollers {
		key := strings.ToLower(name)
		if existing, collision := index[key]; collision {
			return nil, fmt.Errorf("poller names %q and %q differ only by case; rename one to avoid ambiguity", existing, name)
		}
		index[key] = name
	}

	var certFile, keyFile string
	if cfg.TLS != nil {
		certFile = strings.TrimSpace(cfg.TLS.CertFile)
		keyFile = strings.TrimSpace(cfg.TLS.KeyFile)
		if (certFile == "") || (keyFile == "") {
			return nil, fmt.Errorf("section `Tls` requires both cert_file and key_file to be set; got cert_file=%q key_file=%q", certFile, keyFile)
		}
	}

	httpClient := o.TestHTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	jwksURI := ""
	issuer := ""
	scope := ""
	audience := ""
	oauthEnabled := false
	var algOverride []string
	var oidc OIDCConfig

	if cfg.McpAuth != nil {
		issuer = strings.TrimSpace(cfg.McpAuth.Issuer)
		audience = strings.TrimSpace(cfg.McpAuth.Audience)
		if issuer == "" || audience == "" {
			return nil, errors.New("McpAuth.issuer and McpAuth.audience both are required to enable OAuth")
		}
		oidc, err = discoverOIDC(issuer, httpClient, logger)
		if err != nil {
			return nil, fmt.Errorf("failed to discover jwks_uri from issuer %s, Error: %w", issuer, err)
		}
		jwksURI = oidc.JwksURI
		algOverride = normalizeAlgs(cfg.McpAuth.Alg)

		if cfg.McpAuth.Scope != "" {
			scope = strings.TrimSpace(cfg.McpAuth.Scope)
		}
		oauthEnabled = true
	} else {
		logger.Error("OAuth bearer auth disabled as McpAuth is not configured. Falling back to non-oauth workflow")
	}

	exchanger, err := newDelegatedExchanger(cfg, oidc.TokenEndpoint, o.TestHTTPClient, logger)
	if err != nil {
		return nil, err
	}

	app := &App{
		exchanger:    exchanger,
		cfg:          cfg,
		logger:       logger,
		options:      o,
		locks:        lock.New(),
		jwksURI:      jwksURI,
		algOverride:  algOverride,
		scope:        scope,
		oauthEnabled: oauthEnabled,
		audience:     audience,
		issuer:       issuer,
		jwksKeys:     make(map[string]any),
		derivedAlgs:  make(map[string]bool),
		keyAlg:       make(map[string]string),
		httpClient:   httpClient,
		clusterIndex: index,
		certFile:     certFile,
		keyFile:      keyFile,
	}

	// When OAuth is enabled, pre-warm the JWKS so a misconfigured issuer fails
	// fast at startup. With no explicit algorithm override this also derives the
	// permitted signing algorithms from the issuer's published keys.
	if oauthEnabled {
		if err := app.refreshJWKS(); err != nil {
			return nil, fmt.Errorf("failed to fetch jwks from %s: %w", jwksURI, err)
		}
	}

	const catalogPath = "conf/ontap_api_catalog.json"
	if cat, ver, err := catalog.Load(catalogPath); err == nil {
		app.catalog = cat
		app.catalogVersion = ver
		logger.Info("loaded API catalog", slog.Int("endpoints", len(cat)), slog.String("ontap_version", ver), slog.String("path", catalogPath))
	} else {
		logger.Warn("API catalog not found — catalog tools disabled", slog.String("path", catalogPath))
	}

	return app, nil
}

func newDelegatedExchanger(cfg *config.ONTAP, discoveredEndpoint string, testClient *http.Client, logger *slog.Logger) (*delegated.Exchanger, error) {
	var names []string
	for name, p := range cfg.Pollers {
		switch p.AuthMode {
		case "", config.AuthModePoller:
			continue
		case config.AuthModeDelegated:
		default:
			return nil, fmt.Errorf("poller %q: auth_mode must be %q or %q, got %q", name, config.AuthModePoller, config.AuthModeDelegated, p.AuthMode)
		}
		if strings.TrimSpace(p.DelegatedAudience) == "" {
			return nil, fmt.Errorf("poller %q: auth_mode delegated requires delegated_audience (the audience ONTAP's OAuth 2.0 client expects)", name)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, nil
	}
	sort.Strings(names)
	if cfg.McpAuth == nil {
		return nil, fmt.Errorf("pollers %v use auth_mode delegated, which requires the McpAuth section", names)
	}
	if cfg.McpAuth.TokenExchange == nil {
		return nil, fmt.Errorf("pollers %v use auth_mode delegated, which requires McpAuth.token_exchange", names)
	}

	httpClient := testClient
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	ex, err := delegated.NewExchanger(cfg.McpAuth.TokenExchange, discoveredEndpoint, httpClient, logger)
	if err != nil {
		return nil, err
	}
	logger.Info("delegated authentication enabled; these pollers call ONTAP as the signed-in user", slog.Any("pollers", names))
	return ex, nil
}

func (a *App) StartServer() {
	a.logger.Info(version.String())
	if a.options.ReadOnly {
		a.logger.Info("MCP server is running in read-only mode; mutating operations are disabled")
	}
	switch {
	case a.options.Stateless:
		a.logger.Info("MCP server is running in stateless mode; no MCP sessions are kept")
	case a.options.SessionTimeout > 0:
		a.logger.Info("idle MCP sessions will be closed", slog.Duration("session_timeout", a.options.SessionTimeout))
	default:
		a.logger.Warn("session timeout is 0 (disabled); idle MCP sessions are never closed")
	}
	if a.options.JSONResponse {
		a.logger.Info("MCP server is responding with application/json instead of text/event-stream")
	}
	if a.oauthEnabled {
		a.logger.Info("OAuth bearer auth enabled using McpAuth")
	} else {
		a.logger.Error("OAuth bearer auth disabled. Falling back to non-oauth workflow")
	}

	server := a.createMCPServer()
	a.runHTTPServer(server)
}

func (a *App) createMCPServer() *mcp.Server {
	instructions := "IMPORTANT:" + descriptions.Instructions

	server := mcp.NewServer(&mcp.Implementation{Name: config.AppName, Version: version.Info()}, &mcp.ServerOptions{
		Instructions: instructions,
		Logger:       a.logger,
	})

	addTool(a, server, "list_registered_clusters", descriptions.ListClusters, readOnlyAnnotation, a.ListClusters)
	addTool(a, server, "list_qos_policies", descriptions.ListQoSPolicies, readOnlyAnnotation, a.ListQoSPolicies)
	addTool(a, server, "validate_replication", descriptions.ValidateReplication, readOnlyAnnotation, a.ValidateReplication)

	// operation on Volume object
	addTool(a, server, "create_volume", descriptions.CreateVolume, createAnnotation, a.CreateVolume)
	addTool(a, server, "create_snapshot_policy", descriptions.CreateSnapshotPolicy, createAnnotation, a.CreateSnapshotPolicy)
	addTool(a, server, "create_schedule", descriptions.CreateSchedule, createAnnotation, a.CreateSchedule)
	addTool(a, server, "add_schedule_in_snapshot_policy", descriptions.AddScheduleInSnapshotPolicy, createAnnotation, a.AddScheduleInSnapshotPolicy)
	addTool(a, server, "create_qos_policy", descriptions.CreateQoSPolicy, createAnnotation, a.CreateQoSPolicy)
	addTool(a, server, "create_nfs_export_policies", descriptions.CreateNFSExportPolicy, createAnnotation, a.CreateNFSExportPolicy)
	addTool(a, server, "create_nfs_export_policies_rules", descriptions.CreateNFSExportPolicyRules, createAnnotation, a.CreateNFSExportPoliciesRule)
	addTool(a, server, "create_svm", descriptions.CreateSVM, createAnnotation, a.CreateSVM)
	addTool(a, server, "create_cifs_share", descriptions.CreateCIFSShare, createAnnotation, a.CreateCIFSShare)
	addTool(a, server, "create_nfs_service", descriptions.CreateNFSService, createAnnotation, a.CreateNFSService)
	addTool(a, server, "create_cifs_service", descriptions.CreateCIFSService, createAnnotation, a.CreateCIFSService)
	addTool(a, server, "create_qtree", descriptions.CreateQtree, createAnnotation, a.CreateQtree)
	addTool(a, server, "create_nvme_service", descriptions.CreateNVMeService, createAnnotation, a.CreateNVMeService)
	addTool(a, server, "create_iscsi_service", descriptions.CreateIscsiService, createAnnotation, a.CreateIscsiService)
	addTool(a, server, "create_lun", descriptions.CreateLUN, createAnnotation, a.CreateLUN)
	addTool(a, server, "create_network_ip_interface", descriptions.CreateNetworkIPInterface, createAnnotation, a.CreateNetworkIPInterface)
	addTool(a, server, "create_nvme_subsystem", descriptions.CreateNVMeSubsystem, createAnnotation, a.CreateNVMeSubsystem)
	addTool(a, server, "create_nvme_namespace", descriptions.CreateNVMeNamespace, createAnnotation, a.CreateNVMeNamespace)
	addTool(a, server, "create_fcp_service", descriptions.CreateFCPService, createAnnotation, a.CreateFCPService)
	addTool(a, server, "create_fc_interface", descriptions.CreateFCInterface, createAnnotation, a.CreateFCInterface)
	addTool(a, server, "create_igroup", descriptions.CreateIGroup, createAnnotation, a.CreateIGroup)
	addTool(a, server, "create_snapmirror", descriptions.CreateSnapMirror, createAnnotation, a.CreateSnapMirror)
	addTool(a, server, "create_snapshot", descriptions.CreateSnapshot, createAnnotation, a.CreateSnapshot)
	addTool(a, server, "update_snapmirror_transfer", descriptions.UpdateSnapMirrorTransfer, createAnnotation, a.UpdateSnapMirrorTransfer)

	addTool(a, server, "create_svm_peer", descriptions.CreateSVMPeer, createAnnotation, a.CreateSVMPeer)
	addTool(a, server, "delete_svm_peer", descriptions.DeleteSVMPeer, deleteAnnotation, a.DeleteSVMPeer)

	addTool(a, server, "create_dns", descriptions.CreateDNS, createAnnotation, a.CreateDNS)
	addTool(a, server, "delete_dns", descriptions.DeleteDNS, deleteAnnotation, a.DeleteDNS)

	addTool(a, server, "add_nvme_subsystem_host", descriptions.AddNVMeSubsystemHost, createAnnotation, a.AddNVMeSubsystemHost)
	addTool(a, server, "remove_nvme_subsystem_host", descriptions.RemoveNVMeSubsystemHost, deleteAnnotation, a.RemoveNVMeSubsystemHost)

	addTool(a, server, "create_nvme_subsystem_map", descriptions.CreateNVMeSubsystemMap, createAnnotation, a.CreateNVMeSubsystemMap)
	addTool(a, server, "delete_nvme_subsystem_map", descriptions.DeleteNVMeSubsystemMap, deleteAnnotation, a.DeleteNVMeSubsystemMap)

	addTool(a, server, "add_igroup_initiator", descriptions.AddIGroupInitiator, createAnnotation, a.AddIGroupInitiator)
	addTool(a, server, "remove_igroup_initiator", descriptions.RemoveIGroupInitiator, deleteAnnotation, a.RemoveIGroupInitiator)

	addTool(a, server, "create_lun_map", descriptions.CreateLunMap, createAnnotation, a.CreateLunMap)
	addTool(a, server, "delete_lun_map", descriptions.DeleteLunMap, deleteAnnotation, a.DeleteLunMap)

	addTool(a, server, "create_cluster_peer", descriptions.CreateClusterPeer, createAnnotation, a.CreateClusterPeer)
	addTool(a, server, "delete_cluster_peer", descriptions.DeleteClusterPeer, deleteAnnotation, a.DeleteClusterPeer)

	// This section of code, along with the corresponding functions, should be removed before the next release.
	if a.options.ToolMode == "both" || a.options.ToolMode == "legacy" {
		addTool(a, server, "update_volume", descriptions.UpdateVolume, updateAnnotation, a.UpdateVolume)
		addTool(a, server, "delete_volume", descriptions.DeleteVolume, deleteAnnotation, a.DeleteVolume)
		addTool(a, server, "update_snapshot_policy", descriptions.UpdateSnapshotPolicy, updateAnnotation, a.UpdateSnapshotPolicy)
		addTool(a, server, "delete_snapshot_policy", descriptions.DeleteSnapshotPolicy, deleteAnnotation, a.DeleteSnapshotPolicy)
		addTool(a, server, "update_schedule_in_snapshot_policy", descriptions.UpdateScheduleInSnapshotPolicy, updateAnnotation, a.UpdateScheduleInSnapshotPolicy)
		addTool(a, server, "remove_schedule_in_snapshot_policy", descriptions.RemoveScheduleInSnapshotPolicy, deleteAnnotation, a.RemoveScheduleInSnapshotPolicy)
		addTool(a, server, "update_qos_policy", descriptions.UpdateQoSPolicy, updateAnnotation, a.UpdateQosPolicy)
		addTool(a, server, "delete_qos_policy", descriptions.DeleteQoSPolicy, deleteAnnotation, a.DeleteQoSPolicy)
		addTool(a, server, "update_nfs_export_policies", descriptions.UpdateNFSExportPolicy, updateAnnotation, a.UpdateNFSExportPolicy)
		addTool(a, server, "delete_nfs_export_policies", descriptions.DeleteNFSExportPolicy, deleteAnnotation, a.DeleteNFSExportPolicy)
		addTool(a, server, "update_nfs_export_policies_rules", descriptions.UpdateNFSExportPolicyRules, updateAnnotation, a.UpdateNFSExportPoliciesRule)
		addTool(a, server, "delete_nfs_export_policies_rules", descriptions.DeleteNFSExportPolicyRules, deleteAnnotation, a.DeleteNFSExportPoliciesRule)
		addTool(a, server, "update_svm", descriptions.UpdateSVM, updateAnnotation, a.UpdateSVM)
		addTool(a, server, "delete_svm", descriptions.DeleteSVM, deleteAnnotation, a.DeleteSVM)
		addTool(a, server, "update_cifs_share", descriptions.UpdateCIFSShare, updateAnnotation, a.UpdateCIFSShare)
		addTool(a, server, "delete_cifs_share", descriptions.DeleteCIFSShare, deleteAnnotation, a.DeleteCIFSShare)
		addTool(a, server, "update_nfs_service", descriptions.UpdateNFSService, updateAnnotation, a.UpdateNFSService)
		addTool(a, server, "delete_nfs_service", descriptions.DeleteNFSService, deleteAnnotation, a.DeleteNFSService)
		addTool(a, server, "update_cifs_service", descriptions.UpdateCIFSService, updateAnnotation, a.UpdateCIFSService)
		addTool(a, server, "delete_cifs_service", descriptions.DeleteCIFSService, deleteAnnotation, a.DeleteCIFSService)
		addTool(a, server, "update_qtree", descriptions.UpdateQtree, updateAnnotation, a.UpdateQtree)
		addTool(a, server, "delete_qtree", descriptions.DeleteQtree, deleteAnnotation, a.DeleteQtree)
		addTool(a, server, "update_nvme_service", descriptions.UpdateNVMeService, updateAnnotation, a.UpdateNVMeService)
		addTool(a, server, "delete_nvme_service", descriptions.DeleteNVMeService, deleteAnnotation, a.DeleteNVMeService)
		addTool(a, server, "update_iscsi_service", descriptions.UpdateIscsiService, updateAnnotation, a.UpdateIscsiService)
		addTool(a, server, "delete_iscsi_service", descriptions.DeleteIscsiService, deleteAnnotation, a.DeleteIscsiService)
		addTool(a, server, "update_lun", descriptions.UpdateLUN, updateAnnotation, a.UpdateLUN)
		addTool(a, server, "delete_lun", descriptions.DeleteLUN, deleteAnnotation, a.DeleteLUN)
		addTool(a, server, "update_network_ip_interface", descriptions.UpdateNetworkIPInterface, updateAnnotation, a.UpdateNetworkIPInterface)
		addTool(a, server, "delete_network_ip_interface", descriptions.DeleteNetworkIPInterface, deleteAnnotation, a.DeleteNetworkIPInterface)
		addTool(a, server, "update_nvme_subsystem", descriptions.UpdateNVMeSubsystem, updateAnnotation, a.UpdateNVMeSubsystem)
		addTool(a, server, "delete_nvme_subsystem", descriptions.DeleteNVMeSubsystem, deleteAnnotation, a.DeleteNVMeSubsystem)
		addTool(a, server, "update_nvme_namespace", descriptions.UpdateNVMeNamespace, updateAnnotation, a.UpdateNVMeNamespace)
		addTool(a, server, "delete_nvme_namespace", descriptions.DeleteNVMeNamespace, deleteAnnotation, a.DeleteNVMeNamespace)
		addTool(a, server, "update_fcp_service", descriptions.UpdateFCPService, updateAnnotation, a.UpdateFCPService)
		addTool(a, server, "delete_fcp_service", descriptions.DeleteFCPService, deleteAnnotation, a.DeleteFCPService)
		addTool(a, server, "update_fc_interface", descriptions.UpdateFCInterface, updateAnnotation, a.UpdateFCInterface)
		addTool(a, server, "delete_fc_interface", descriptions.DeleteFCInterface, deleteAnnotation, a.DeleteFCInterface)
		addTool(a, server, "update_igroup", descriptions.UpdateIGroup, updateAnnotation, a.UpdateIGroup)
		addTool(a, server, "delete_igroup", descriptions.DeleteIGroup, deleteAnnotation, a.DeleteIGroup)
		addTool(a, server, "update_snapmirror", descriptions.UpdateSnapMirror, updateAnnotation, a.UpdateSnapMirror)
		addTool(a, server, "delete_snapmirror", descriptions.DeleteSnapMirror, deleteAnnotation, a.DeleteSnapMirror)
		addTool(a, server, "initialize_snapmirror", descriptions.InitializeSnapMirror, updateAnnotation, a.InitializeSnapMirror)
		addTool(a, server, "break_snapmirror", descriptions.BreakSnapMirror, updateAnnotation, a.BreakSnapMirror)
		addTool(a, server, "resync_snapmirror", descriptions.ResyncSnapMirror, updateAnnotation, a.ResyncSnapMirror)
		addTool(a, server, "delete_snapshot", descriptions.DeleteSnapshot, deleteAnnotation, a.DeleteSnapshot)
		addTool(a, server, "restore_snapshot", descriptions.RestoreSnapshot, updateAnnotation, a.RestoreSnapshot)
	}
	if a.options.ToolMode == "both" || a.options.ToolMode == "multiplex" {
		addTool(a, server, "modify_volume", descriptions.ModifyVolume, updateAnnotation, a.ModifyVolume)
		addTool(a, server, "modify_snapshot_policy", descriptions.ModifySnapshotPolicy, updateAnnotation, a.ModifySnapshotPolicy)
		addTool(a, server, "modify_schedule_in_snapshot_policy", descriptions.ModifyScheduleInSnapshotPolicy, updateAnnotation, a.ModifyScheduleInSnapshotPolicy)
		addTool(a, server, "modify_qos_policy", descriptions.ModifyQoSPolicy, updateAnnotation, a.ModifyQoSPolicy)
		addTool(a, server, "modify_nfs_export_policies", descriptions.ModifyNFSExportPolicy, updateAnnotation, a.ModifyNFSExportPolicy)
		addTool(a, server, "modify_nfs_export_policies_rules", descriptions.ModifyNFSExportPoliciesRule, updateAnnotation, a.ModifyNFSExportPoliciesRule)
		addTool(a, server, "modify_svm", descriptions.ModifySVM, updateAnnotation, a.ModifySVM)
		addTool(a, server, "modify_cifs_share", descriptions.ModifyCIFSShare, updateAnnotation, a.ModifyCIFSShare)
		addTool(a, server, "modify_nfs_service", descriptions.ModifyNFSService, updateAnnotation, a.ModifyNFSService)
		addTool(a, server, "modify_cifs_service", descriptions.ModifyCIFSService, updateAnnotation, a.ModifyCIFSService)
		addTool(a, server, "modify_qtree", descriptions.ModifyQtree, updateAnnotation, a.ModifyQtree)
		addTool(a, server, "modify_nvme_service", descriptions.ModifyNVMeService, updateAnnotation, a.ModifyNVMeService)
		addTool(a, server, "modify_iscsi_service", descriptions.ModifyIscsiService, updateAnnotation, a.ModifyIscsiService)
		addTool(a, server, "modify_lun", descriptions.ModifyLUN, updateAnnotation, a.ModifyLUN)
		addTool(a, server, "modify_network_ip_interface", descriptions.ModifyNetworkIPInterface, updateAnnotation, a.ModifyNetworkIPInterface)
		addTool(a, server, "modify_nvme_subsystem", descriptions.ModifyNVMeSubsystem, updateAnnotation, a.ModifyNVMeSubsystem)
		addTool(a, server, "modify_nvme_namespace", descriptions.ModifyNVMeNamespace, updateAnnotation, a.ModifyNVMeNamespace)
		addTool(a, server, "modify_fcp_service", descriptions.ModifyFCPService, updateAnnotation, a.ModifyFCPService)
		addTool(a, server, "modify_fc_interface", descriptions.ModifyFCInterface, updateAnnotation, a.ModifyFCInterface)
		addTool(a, server, "modify_igroup", descriptions.ModifyIGroup, updateAnnotation, a.ModifyIGroup)
		addTool(a, server, "modify_snapmirror", descriptions.ModifySnapMirror, updateAnnotation, a.ModifySnapMirror)
		addTool(a, server, "modify_snapshot", descriptions.ModifySnapshot, updateAnnotation, a.ModifySnapshot)
		addTool(a, server, "abort_snapmirror_transfer", descriptions.AbortSnapMirrorTransfer, updateAnnotation, a.AbortSnapMirrorTransfer)

	}

	if a.catalog != nil {
		addTool(a, server, "list_ontap_endpoints", descriptions.ListOntapEndpoints, readOnlyAnnotation, a.ListOntapEndpoints)
		addTool(a, server, "search_ontap_endpoints", descriptions.SearchOntapEndpoints, readOnlyAnnotation, a.SearchOntapEndpoints)
		addTool(a, server, "describe_ontap_endpoint", descriptions.DescribeOntapEndpoint, readOnlyAnnotation, a.DescribeOntapEndpoint)
	}
	addTool(a, server, "ontap_get", descriptions.OntapGet, readOnlyAnnotation, a.OntapGet)

	return server
}

func (a *App) runHTTPServer(server *mcp.Server) {
	var urlPath, transportMethod string
	address := net.JoinHostPort(a.options.Host, strconv.Itoa(a.options.Port))
	tlsEnabled := a.certFile != "" && a.keyFile != ""
	if tlsEnabled {
		urlPath = "https://" + address
		transportMethod = "HTTPS"
	} else {
		urlPath = "http://" + address
		transportMethod = "HTTP"
	}

	a.logger.Info("starting MCP server over",
		slog.String("transport", transportMethod),
		slog.String("url", urlPath),
		slog.String("host", a.options.Host),
		slog.Int("port", a.options.Port))

	//goland:noinspection HttpUrlsUsage
	a.logger.Info("MCP server endpoint available", slog.String("url", urlPath))
	a.logger.Info("Server ready to accept connections")

	httpServer := &http.Server{
		Addr:              address,
		Handler:           a.newHTTPHandler(server),
		ReadHeaderTimeout: 60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	if tlsEnabled {
		httpServer.TLSConfig = &tls.Config{
			MinVersion: tls.VersionTLS13,
		}
		if err := httpServer.ListenAndServeTLS(a.certFile, a.keyFile); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.logger.Error("http server failed to start",
				slog.Any("error", err),
				slog.String("url", urlPath),
				slog.String("cert_file", a.certFile),
				slog.String("key_file", a.keyFile))
			os.Exit(1)
		}
	} else {
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.logger.Error("http server failed to start",
				slog.Any("error", err))
			os.Exit(1)
		}
	}

	a.logger.Info("mcp server shutdown gracefully")
}

// newHTTPHandler returns the routes the HTTP server serves: /health, the OAuth
// metadata endpoint when OAuth is enabled, and the MCP endpoint.
func (a *App) newHTTPHandler(server *mcp.Server) http.Handler {
	var handler http.Handler

	handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:      a.options.Stateless,
		JSONResponse:   a.options.JSONResponse,
		SessionTimeout: a.options.SessionTimeout,
	})

	if a.options.InspectTraffic {
		prevHandler := handler
		loggingHandler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// Example debugging; you could also capture the response.
			body, err := io.ReadAll(req.Body)
			if err != nil {
				a.logger.Error("failed to read request body", slog.Any("error", err))
				http.Error(w, "failed to read request body", http.StatusBadRequest)
				return
			}
			//goland:noinspection GoUnhandledErrorResult
			req.Body.Close() //nolint:gosec
			req.Body = io.NopCloser(bytes.NewBuffer(body))
			fmt.Println(req.Method, string(body))

			lrw := &loggingResponseWriter{ResponseWriter: w, statusCode: http.StatusOK}
			prevHandler.ServeHTTP(lrw, req)
			fmt.Printf("Response: status=%d, body=\n%s\n", lrw.statusCode, lrw.body.String())
		})
		handler = loggingHandler
	}

	// Setup routing
	mux := http.NewServeMux()

	// Health check endpoint
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	if a.oauthEnabled {
		var scopesSupported []string
		if a.scope != "" {
			scopesSupported = []string{a.scope}
		}
		metadata := &oauthex.ProtectedResourceMetadata{
			Resource:             a.audience,
			ScopesSupported:      scopesSupported,
			AuthorizationServers: []string{a.issuer},
		}
		mux.Handle("/.well-known/oauth-protected-resource", auth.ProtectedResourceMetadataHandler(metadata))

		// MCP endpoint (OAuth authorization required, with logging)
		mux.Handle("/", LoggingMiddleware(a.OAuthMiddleware(handler)))
	} else {
		mux.Handle("/", handler)
	}

	// Outermost, so a cross-origin request is rejected and logged before the
	// OAuth and logging middleware run. /health and the OAuth metadata
	// endpoint only serve GET, which is always allowed.
	return a.crossOriginProtection().Handler(mux)
}

// crossOriginProtection rejects cross-origin requests from browsers. Without
// it, any web page the user opens could POST to this server, for example to
// localhost, and call tools that change ONTAP. MCP clients are not browsers:
// they send neither Sec-Fetch-Site nor Origin, so they are unaffected.
// GET, HEAD, and OPTIONS are always allowed; none of them changes state here.
func (a *App) crossOriginProtection() *http.CrossOriginProtection {
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.logger.Warn("rejected cross-origin browser request",
			slog.String("method", r.Method),
			slog.String("origin", r.Header.Get("Origin")),
			slog.String("sec_fetch_site", r.Header.Get("Sec-Fetch-Site")),
			slog.String("remote_addr", r.RemoteAddr))
		http.Error(w, "Forbidden: cross-origin requests are not allowed", http.StatusForbidden)
	}))
	return protection
}

type clusterInfo struct {
	Name         string `json:"name"`
	ONTAPVersion string `json:"ontap_version"`
	Model        string `json:"model"`
}

func (a *App) resolveCluster(input string) (string, bool) {
	canonical, ok := a.clusterIndex[strings.ToLower(input)]
	return canonical, ok
}

func (a *App) getClusterRemote(ctx context.Context, cluster string) (ontap.Remote, error) {
	canonical, ok := a.resolveCluster(cluster)
	if !ok {
		return ontap.Remote{}, fmt.Errorf("cluster %s not found", cluster)
	}

	if cached, ok := a.versionCache.Load(canonical); ok {
		cv := cached.(cachedVersion)
		if time.Since(cv.fetched) < versionCacheTTL {
			return cv.remote, nil
		}
	}

	client, err := a.getClient(cluster)
	if err != nil {
		return ontap.Remote{}, err
	}
	remote, err := client.GetClusterInfo(ctx)
	if err != nil {
		return ontap.Remote{}, err
	}
	a.versionCache.Store(canonical, cachedVersion{remote: remote, fetched: time.Now()})
	return remote, nil
}

func (a *App) getClusterVersion(ctx context.Context, cluster string) (string, string, error) {
	remote, err := a.getClusterRemote(ctx, cluster)
	if err != nil {
		return "", "", err
	}
	ver := fmt.Sprintf("%d.%d", remote.Version.Generation, remote.Version.Major)
	return ver, remote.Model, nil
}

func (a *App) ListClusters(ctx context.Context, _ *mcp.CallToolRequest, _ tool.ListClusterParams) (*mcp.CallToolResult, any, error) {
	clusters := slices.Clone(a.cfg.PollersOrdered)
	slices.Sort(clusters)

	infos := make([]clusterInfo, 0, len(clusters))
	for _, name := range clusters {
		ver, model, err := a.getClusterVersion(ctx, name)
		if err != nil {
			a.logger.Warn("failed to fetch cluster info", slog.String("cluster", name), slog.String("error", err.Error()))
			infos = append(infos, clusterInfo{Name: name})
			continue
		}
		infos = append(infos, clusterInfo{Name: name, ONTAPVersion: ver, Model: model})
	}

	data, err := json.Marshal(infos)
	if err != nil {
		return errorResult(err), nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(data)},
		},
	}, nil, nil
}

func (a *App) ListOntapEndpoints(_ context.Context, _ *mcp.CallToolRequest, p tool.ListEndpointsParams) (*mcp.CallToolResult, any, error) {
	var results []catalog.SearchResult
	exact := true
	if p.Match != "" {
		results, exact = a.catalog.Search(p.Match)
	} else {
		results = a.catalog.ListAll()
	}
	if len(results) == 0 {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "No endpoints found"}}}, nil, nil
	}

	var sb strings.Builder
	if exact {
		fmt.Fprintf(&sb, "Found %d endpoints:\n", len(results))
	} else {
		fmt.Fprintf(&sb, "No exact match for %q. Closest endpoints:\n", p.Match)
	}
	for _, r := range results {
		fmt.Fprintf(&sb, "%s — %s\n", r.Path, r.Endpoint.Summary)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: sb.String()}}}, nil, nil
}

func (a *App) SearchOntapEndpoints(_ context.Context, _ *mcp.CallToolRequest, p tool.SearchEndpointsParams) (*mcp.CallToolResult, any, error) {
	if p.Query == "" {
		return errorResult(errors.New("query parameter is required")), nil, nil
	}
	results, exact := a.catalog.Search(p.Query)
	if len(results) == 0 {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "No endpoints found matching: " + p.Query}},
		}, nil, nil
	}

	var sb strings.Builder
	if exact {
		fmt.Fprintf(&sb, "Found %d endpoints matching %q:\n", len(results), p.Query)
	} else {
		fmt.Fprintf(&sb, "No exact match for %q. Closest endpoints:\n", p.Query)
	}
	for _, r := range results {
		fmt.Fprintf(&sb, "%s — %s\n", r.Path, r.Endpoint.Summary)
	}
	sb.WriteString("\nCall describe_ontap_endpoint for filters and fields before calling ontap_get.")
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: sb.String()}}}, nil, nil
}

func (a *App) DescribeOntapEndpoint(ctx context.Context, _ *mcp.CallToolRequest, p tool.DescribeEndpointParams) (*mcp.CallToolResult, any, error) {
	if p.Path == "" {
		return errorResult(errors.New("path parameter is required")), nil, nil
	}
	ep, ok := a.catalog[p.Path]
	if !ok {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "Endpoint not found: " + p.Path + ". Use list_ontap_endpoints or search_ontap_endpoints to discover valid paths."}},
		}, nil, nil
	}

	var versionNote string
	if p.Cluster != "" {
		if ontapVer, _, err := a.getClusterVersion(ctx, p.Cluster); err == nil {
			ep = ep.FilterByVersion(ontapVer)
			versionNote = ", filtered for ONTAP " + ontapVer
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "%s (since %s%s)\n", p.Path, ep.Introduced, versionNote)

	if len(ep.PathParams) > 0 {
		names := make([]string, 0, len(ep.PathParams))
		for k := range ep.PathParams {
			names = append(names, k)
		}
		sort.Strings(names)
		sb.WriteString("Path parameters required, supply via path_params in ontap_get:\n")
		for _, name := range names {
			pp := ep.PathParams[name]
			if pp.Desc != "" {
				fmt.Fprintf(&sb, "  %s — %s\n", name, pp.Desc)
			} else {
				fmt.Fprintf(&sb, "  %s\n", name)
			}
		}
	}

	if len(ep.Filters) > 0 {
		names := make([]string, 0, len(ep.Filters))
		for k := range ep.Filters {
			names = append(names, k)
		}
		sort.Strings(names)
		sb.WriteString("Filters (a name whose part before the first dot is listed under Fields is also valid in 'fields'):\n")
		for _, name := range names {
			f := ep.Filters[name]
			typ := f.Type
			if typ == "" {
				typ = "string"
			}
			var ann string
			switch {
			case typ != "string" && f.Since != "":
				ann = "(" + typ + "," + f.Since + ")"
			case typ != "string":
				ann = "(" + typ + ")"
			case f.Since != "":
				ann = "(" + f.Since + ")"
			}
			if f.Desc != "" {
				fmt.Fprintf(&sb, "  %s%s — %s\n", name, ann, f.Desc)
			} else {
				fmt.Fprintf(&sb, "  %s%s\n", name, ann)
			}
		}
	}

	if len(ep.Fields) > 0 {
		names := make([]string, 0, len(ep.Fields))
		for k := range ep.Fields {
			names = append(names, k)
		}
		sort.Strings(names)
		sb.WriteString("Fields:\n")
		for _, name := range names {
			f := ep.Fields[name]
			label := name
			if f.Since != "" {
				label += "(" + f.Since + ")"
			}
			if f.Desc != "" {
				fmt.Fprintf(&sb, "  %s — %s\n", label, f.Desc)
			} else {
				fmt.Fprintf(&sb, "  %s\n", label)
			}
		}
	}

	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: sb.String()}}}, nil, nil
}

func (a *App) OntapGet(ctx context.Context, _ *mcp.CallToolRequest, p tool.OntapGetParams) (*mcp.CallToolResult, any, error) {
	if p.Cluster == "" {
		return errorResult(errors.New("cluster_name is required")), nil, nil
	}
	if p.Path == "" {
		return errorResult(errors.New("path is required")), nil, nil
	}
	if !strings.HasPrefix(p.Path, "/") {
		return errorResult(fmt.Errorf("path must start with /, got %q", p.Path)), nil, nil
	}
	var query string
	p.Path, query = normalizePath(p.Path)

	if p.PathParams == nil {
		p.PathParams = make(map[string]string)
	}
	if p.Filters == nil {
		p.Filters = make(map[string]string)
	}
	if query != "" {
		if err := applyPathQuery(&p, query); err != nil {
			return errorResult(err), nil, nil
		}
	}

	// The catalog is keyed by the template path, not the resolved one.
	templatePath := p.Path

	// Resolve any path-parameter placeholders (e.g. {volume.uuid}) before making the request.
	resolvedPath := p.Path
	for k, v := range p.PathParams {
		escaped := url.PathEscape(v)
		resolvedPath = strings.ReplaceAll(resolvedPath, "{"+k+"}", escaped)
	}
	if strings.Contains(resolvedPath, "{") {
		return errorResult(fmt.Errorf("path %q has unresolved placeholders. Provide their values via path_params (e.g. {\"volume.uuid\": \"<value>\"})", resolvedPath)), nil, nil
	}
	p.Path = resolvedPath

	a.locks.RLock(p.Cluster)
	defer a.locks.RUnlock(p.Cluster)

	client, err := a.getClient(p.Cluster)
	if err != nil {
		return errorResult(err), nil, err
	}

	params := url.Values{}
	for k, v := range p.Filters {
		params.Set(k, v)
	}
	if p.Fields != "" {
		params.Set("fields", p.Fields)
	}
	if p.MaxRecords > 0 {
		params.Set("max_records", strconv.Itoa(p.MaxRecords))
	}
	// ignore_unknown_fields was introduced in ONTAP 9.11. skip for older clusters.
	ver, _, _ := a.getClusterVersion(ctx, p.Cluster)
	if ver == "" || catalog.CompareVersions(ver, "9.11") >= 0 {
		params.Set("ignore_unknown_fields", "true")
	}
	unknown := a.unknownFields(templatePath, p.Fields, ver)
	var fieldsHint string
	if p.Fields == "" {
		fieldsHint = a.availableFieldsHint(templatePath, ver)
	}

	raw, err := client.GenericGet(ctx, p.Path, params, p.MaxRecords)
	if err != nil {
		err = a.withPathSuggestions(err, templatePath)
		return errorResult(err), nil, err
	}

	// Hints go in separate content items so the JSON in the first one stays parseable.
	content := []mcp.Content{&mcp.TextContent{Text: string(stripLinks(raw))}}
	if len(unknown) > 0 {
		content = append(content, &mcp.TextContent{
			Text: "Not in the ONTAP API schema for this version, so likely ignored: " + strings.Join(unknown, ", ") + ". Call describe_ontap_endpoint for valid fields.",
		})
	}
	if fieldsHint != "" {
		content = append(content, &mcp.TextContent{Text: fieldsHint})
	}
	return &mcp.CallToolResult{Content: content}, nil, nil
}

// normalizePath removes a leading /api (GenericGet adds it) and a trailing slash, and splits off any query string.
func normalizePath(path string) (string, string) {
	path, query, _ := strings.Cut(path, "?")
	if strings.HasPrefix(path, "/api/") {
		path = path[len("/api"):]
	}
	if len(path) > 1 {
		path = strings.TrimSuffix(path, "/")
	}
	return path, query
}

// applyPathQuery moves query parameters written in the path into fields, max_records and filters,
// without overriding values set explicitly.
func applyPathQuery(p *tool.OntapGetParams, query string) error {
	values, err := url.ParseQuery(query)
	if err != nil {
		return fmt.Errorf("invalid query string in path %q: put query parameters in fields and filters instead", query)
	}
	for k, v := range values {
		switch k {
		case "fields":
			if p.Fields == "" {
				p.Fields = v[0]
			}
		case "max_records":
			if n, err := strconv.Atoi(v[0]); err == nil && p.MaxRecords == 0 {
				p.MaxRecords = n
			}
		default:
			if _, ok := p.Filters[k]; !ok {
				p.Filters[k] = v[0]
			}
		}
	}
	return nil
}

// withPathSuggestions adds catalog paths similar to path when ONTAP reports that the API does not exist.
func (a *App) withPathSuggestions(err error, path string) error {
	var ce ontap.ClusterError
	if a.catalog == nil || !errors.As(err, &ce) || ce.StatusCode != http.StatusNotFound || ce.Err.Code != "3" {
		return err
	}
	suggestions := a.catalog.SuggestPaths(path, 5)
	if len(suggestions) == 0 {
		return err
	}
	return fmt.Errorf("%w. Did you mean: %s? Call search_ontap_endpoints to find valid paths",
		err, strings.Join(suggestions, ", "))
}

// availableFieldsHint lists the catalog's top-level fields for path on version ver, or "" if none.
func (a *App) availableFieldsHint(path, ver string) string {
	ep, ok := a.catalog[path]
	if !ok {
		return ""
	}
	if ver != "" {
		ep = ep.FilterByVersion(ver)
	}
	if len(ep.Fields) == 0 {
		return ""
	}
	names := slices.Sorted(maps.Keys(ep.Fields))
	return "Only key fields were returned. Available fields: " + strings.Join(names, ", ") +
		". Use dot-notation for nested values (e.g. svm.name) and call describe_ontap_endpoint for sub-fields."
}

// unknownFields returns requested fields whose top-level name is not a field of the response schema
// in the catalog for path on version ver. Filters are not consulted: some are query-only (e.g. is_constituent)
// and do not appear in the response.
// It returns nil when ver is unknown, older than 9.11 (no ignore_unknown_fields), or newer than the catalog.
func (a *App) unknownFields(path, fields, ver string) []string {
	if fields == "" || ver == "" || catalog.CompareVersions(ver, "9.11") < 0 {
		return nil
	}
	if a.catalogVersion != "" && catalog.CompareVersions(ver, a.catalogVersion) > 0 {
		return nil
	}
	ep, ok := a.catalog[path]
	if !ok {
		return nil
	}
	ep = ep.FilterByVersion(ver)
	if len(ep.Fields) == 0 {
		return nil
	}
	var unknown []string
	for f := range strings.SplitSeq(fields, ",") {
		f = strings.TrimSpace(f)
		top, _, _ := strings.Cut(f, ".")
		if top == "" || top == "*" || top == "**" {
			continue
		}
		if _, ok := ep.Fields[top]; !ok {
			unknown = append(unknown, f)
		}
	}
	return unknown
}

func errorResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: err.Error()},
		},
		IsError: true,
	}
}

func stripLinks(raw json.RawMessage) json.RawMessage {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	stripped := stripLinksValue(v)
	out, err := json.Marshal(stripped)
	if err != nil {
		return raw
	}
	return out
}

func stripLinksValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, child := range val {
			if k == "_links" {
				continue
			}
			out[k] = stripLinksValue(child)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = stripLinksValue(item)
		}
		return out
	default:
		return v
	}
}

func (a *App) getClient(cluster string) (*rest.Client, error) {
	canonical, ok := a.resolveCluster(cluster)
	if !ok {
		return nil, fmt.Errorf("cluster %s not found", cluster)
	}
	poller := a.cfg.Pollers[canonical]
	var client *rest.Client
	if a.options.TestHTTPClient != nil {
		client = rest.NewWithClient(poller, a.options.TestHTTPClient)
	} else {
		client = rest.New(poller)
	}
	if poller.IsDelegated() && a.exchanger != nil {
		client.WithTokenSource(a.exchanger)
	}
	return client, nil
}

var (
	readOnlyAnnotation = mcp.ToolAnnotations{
		ReadOnlyHint: true,
	}
	createAnnotation = mcp.ToolAnnotations{
		DestructiveHint: new(false),
	}
	updateAnnotation = mcp.ToolAnnotations{
		DestructiveHint: new(true),
		IdempotentHint:  true,
	}
	deleteAnnotation = mcp.ToolAnnotations{
		DestructiveHint: new(true),
		IdempotentHint:  true,
	}
)

func addTool[In, Out any](a *App, server *mcp.Server, name string, description string, annotations mcp.ToolAnnotations, handler mcp.ToolHandlerFor[In, Out]) {
	if a.options.ReadOnly && !annotations.ReadOnlyHint {
		a.logger.Warn("skipping registration of destructive tool in read-only mode", slog.String("tool", name))
		return
	}
	tt := &mcp.Tool{
		Name:        name,
		Description: description,
		Annotations: &annotations,
	}

	// Check if the tool handlers in param has any fields. If it doesn't, create a schema with an empty properties
	// Workaround for https://github.com/modelcontextprotocol/go-sdk/issues/693
	typeFor := reflect.TypeFor[In]()

	if typeFor.Kind() == reflect.Pointer {
		typeFor = typeFor.Elem()
	}

	if typeFor.Kind() == reflect.Struct && typeFor.NumField() == 0 {
		tt.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
	}

	safeHandler := func(ctx context.Context, req *mcp.CallToolRequest, params In) (*mcp.CallToolResult, Out, error) {
		var (
			res *mcp.CallToolResult
			out Out
			err error
		)
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					a.logger.Error("panic in tool handler",
						slog.String("tool", name),
						slog.Any("panic", rec),
						slog.String("stack", string(debug.Stack())))
					res = errorResult(fmt.Errorf("internal error in tool %s", name))
				}
			}()
			res, out, err = handler(a.withIdentity(ctx, req), req, params)
		}()
		return res, out, err
	}

	mcp.AddTool(server, tt, safeHandler)
}

func (a *App) withIdentity(ctx context.Context, req *mcp.CallToolRequest) context.Context {
	if a.exchanger == nil || req == nil || req.Extra == nil {
		return ctx
	}
	if id, ok := identityFromTokenInfo(req.Extra.TokenInfo); ok {
		return delegated.WithIdentity(ctx, id)
	}
	return ctx
}

type loggingResponseWriter struct {
	http.ResponseWriter
	statusCode int
	body       bytes.Buffer
}

func (lrw *loggingResponseWriter) WriteHeader(code int) {
	lrw.statusCode = code
	lrw.ResponseWriter.WriteHeader(code)
}

func (lrw *loggingResponseWriter) Write(b []byte) (int, error) {
	lrw.body.Write(b)
	return lrw.ResponseWriter.Write(b)
}

func (lrw *loggingResponseWriter) Flush() {
	if f, ok := lrw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// parseSize parses size strings in multiple formats
// - Raw bytes: "104857600" → 104857600
// - With units: "100MB", "2GB", "1TB"
// - Short units: "100M", "2G", "1T"
// - Case insensitive: "100mb", "2gb", etc.
// Returns size in bytes, or error if format is invalid.
func parseSize(size string) (int64, error) {
	if size == "" {
		return 0, errors.New("size is empty")
	}

	size = strings.TrimSpace(size)

	// Parse with unit suffix first (e.g., "100MB", "2GB", "100M", "2G")
	var num float64
	var unit string

	// Try parsing "100MB", "100GB", "100TB" format
	if n, err := fmt.Sscanf(size, "%f%s", &num, &unit); err == nil && n == 2 {
		// Successfully parsed number with unit
		unit = strings.ToUpper(unit)

		switch unit {
		case "KB", "K":
			return int64(num * 1024), nil
		case "MB", "M":
			return int64(num * 1024 * 1024), nil
		case "GB", "G":
			return int64(num * 1024 * 1024 * 1024), nil
		case "TB", "T":
			return int64(num * 1024 * 1024 * 1024 * 1024), nil
		default:
			return 0, fmt.Errorf("invalid size unit '%s'. Supported: KB, MB, GB, TB (or K, M, G, T), or raw bytes", unit)
		}
	}

	// Try parsing as raw number (bytes) - only if no unit was found
	var sizeBytes int64
	if num, err := fmt.Sscanf(size, "%d", &sizeBytes); err == nil && num == 1 {
		// Successfully parsed as raw bytes
		return sizeBytes, nil
	}

	return 0, fmt.Errorf("invalid size format '%s'. Use '100MB', '2GB', '1TB', or raw bytes", size)
}
