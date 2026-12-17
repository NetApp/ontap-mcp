package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/netapp/ontap-mcp/ontap"
	"github.com/netapp/ontap-mcp/rest"
	"github.com/netapp/ontap-mcp/tool"
)

type ReplicationCheck struct {
	Name       string `json:"name"`
	Scope      string `json:"scope"`
	Passed     bool   `json:"passed"`
	Verifiable bool   `json:"verifiable"`
	Message    string `json:"message"`
}

type ValidateReplicationResponse struct {
	Message              string             `json:"message"`
	CanReplicate         bool               `json:"can_replicate"`
	SourceVersion        string             `json:"source_version,omitempty"`
	DestinationVersion   string             `json:"destination_version,omitempty"`
	Checks               []ReplicationCheck `json:"checks"`
	MissingPrerequisites []string           `json:"missing_prerequisites"`
}

type validateReplicationArgs struct {
	sourceCluster      string
	destinationCluster string
	sourceSVM          string
	destinationSVM     string
	// sourceVolume and destinationVolume are set only for volume endpoints.
	sourceVolume      string
	destinationVolume string
	// endpointKind and the full endpoint paths are set when source.path and destination.path are supplied.
	endpointKind    endpointKind
	sourcePath      string
	destinationPath string
	policyName      string
	checkSVMPeer    bool
	// unregisteredSourceCluster is the ONTAP name of a source cluster that is not registered
	// with this server but is reachable through an SVM peer of the destination SVM. When set,
	// only destination-side checks run; ONTAP validates the source when the relationship is created.
	unregisteredSourceCluster string
	unregisteredSourcePeers   []rest.SVMPeer
	// discoveredSourceCluster is the registered source cluster found through the destination
	// SVM's peer when source_cluster_name was omitted.
	discoveredSourceCluster string
	// sourceClusterOmitted is set when validate_replication was called without
	// source_cluster_name; the source is then looked up from the destination, as create does.
	sourceClusterOmitted bool
}

func newValidateReplication(p tool.ValidateReplicationParams) (validateReplicationArgs, error) {
	args := validateReplicationArgs{
		sourceCluster:      strings.TrimSpace(p.SourceCluster),
		destinationCluster: strings.TrimSpace(p.DestinationCluster),
		sourceSVM:          strings.TrimSpace(p.SourceSVM),
		destinationSVM:     strings.TrimSpace(p.DestinationSVM),
		policyName:         strings.TrimSpace(p.PolicyName),
	}
	if args.destinationCluster == "" {
		return validateReplicationArgs{}, errors.New("destination_cluster_name is required")
	}
	if args.sourceCluster == "" {
		// Like create_snapmirror: the source is assumed to be on the destination cluster, and a
		// source SVM found only through an SVM peer is looked up from there.
		args.sourceCluster = args.destinationCluster
		args.sourceClusterOmitted = true
	}

	if (args.sourceSVM == "") != (args.destinationSVM == "") {
		return validateReplicationArgs{}, errors.New("source_svm and destination_svm must be provided together")
	}
	sourcePath := strings.TrimSpace(p.SourcePath)
	destinationPath := strings.TrimSpace(p.DestinationPath)
	if (sourcePath == "") != (destinationPath == "") {
		return validateReplicationArgs{}, errors.New("source.path and destination.path must be provided together")
	}
	if sourcePath != "" {
		source, destination, err := parseReplicationPaths(sourcePath, destinationPath)
		if err != nil {
			return validateReplicationArgs{}, err
		}
		if args.sourceSVM != "" && (!strings.EqualFold(args.sourceSVM, source.svm) || !strings.EqualFold(args.destinationSVM, destination.svm)) {
			return validateReplicationArgs{}, errors.New("source_svm and destination_svm must match their endpoint paths")
		}
		args.sourceSVM = source.svm
		args.destinationSVM = destination.svm
		args.endpointKind = source.kind
		args.sourcePath = source.path()
		args.destinationPath = destination.path()
		if source.kind == endpointVolume {
			args.sourceVolume = source.name
			args.destinationVolume = destination.name
		}
	}
	if strings.EqualFold(args.sourceCluster, args.destinationCluster) {
		switch {
		case args.sourcePath != "" && strings.EqualFold(args.sourcePath, args.destinationPath):
			return validateReplicationArgs{}, fmt.Errorf("source.path and destination.path are the same endpoint (%s) on the same cluster; SnapMirror needs a different destination", args.sourcePath)
		case args.sourcePath == "" && args.sourceSVM != "" && strings.EqualFold(args.sourceSVM, args.destinationSVM):
			return validateReplicationArgs{}, fmt.Errorf("source_svm and destination_svm are the same SVM (%s) on the same cluster; give endpoint paths or a different destination SVM", args.sourceSVM)
		}
	}
	args.checkSVMPeer = args.sourceSVM != "" &&
		(!strings.EqualFold(args.sourceCluster, args.destinationCluster) ||
			!strings.EqualFold(args.sourceSVM, args.destinationSVM))
	if strings.EqualFold(args.sourceCluster, args.destinationCluster) &&
		args.sourceSVM == "" && args.sourcePath == "" {
		if args.sourceClusterOmitted {
			return validateReplicationArgs{}, errors.New("source_cluster_name is required unless source_svm/destination_svm or source.path/destination.path are given")
		}
		return validateReplicationArgs{}, errors.New("same-cluster validation requires source_svm/destination_svm or source.path/destination.path")
	}
	return args, nil
}

// endpointKind is the kind of storage a SnapMirror endpoint path names.
type endpointKind string

const (
	endpointVolume           endpointKind = "volume"
	endpointSVM              endpointKind = "svm"
	endpointConsistencyGroup endpointKind = "consistency_group"
	endpointBucket           endpointKind = "s3_bucket"
)

// endpointPrefixes maps the ONTAP path prefix after "<svm>:" to the endpoint kind it names.
var endpointPrefixes = []struct {
	prefix string
	kind   endpointKind
}{
	{prefix: "/cg/", kind: endpointConsistencyGroup},
	{prefix: "/bucket/", kind: endpointBucket},
}

type replicationEndpoint struct {
	svm  string
	kind endpointKind
	// name is the volume, consistency group or bucket name; empty for an SVM endpoint.
	name string
}

// path returns the endpoint in ONTAP's SnapMirror path form.
func (e replicationEndpoint) path() string {
	for _, p := range endpointPrefixes {
		if p.kind == e.kind {
			return e.svm + ":" + p.prefix + e.name
		}
	}
	return e.svm + ":" + e.name
}

const replicationPathFormats = "<svm>:<volume>, <svm>: (SVM DR), <svm>:/cg/<consistency group> or <svm>:/bucket/<bucket>"

// parseReplicationPath parses a SnapMirror endpoint path: <svm>:<volume> for a volume,
// <svm>: for SVM DR, <svm>:/cg/<name> for a consistency group and <svm>:/bucket/<name> for an S3 bucket.
func parseReplicationPath(path, field string) (replicationEndpoint, error) {
	invalid := fmt.Errorf("%s must use one of the formats %s", field, replicationPathFormats)
	svm, afterSvm, found := strings.Cut(strings.TrimSpace(path), ":")
	svm, afterSvm = strings.TrimSpace(svm), strings.TrimSpace(afterSvm)
	if !found || svm == "" || strings.Contains(afterSvm, ":") {
		return replicationEndpoint{}, invalid
	}
	if afterSvm == "" {
		return replicationEndpoint{svm: svm, kind: endpointSVM}, nil
	}
	for _, p := range endpointPrefixes {
		if name, ok := strings.CutPrefix(afterSvm, p.prefix); ok {
			if name == "" || strings.Contains(name, "/") {
				return replicationEndpoint{}, invalid
			}
			return replicationEndpoint{svm: svm, kind: p.kind, name: name}, nil
		}
	}
	if strings.Contains(afterSvm, "/") {
		return replicationEndpoint{}, invalid
	}
	return replicationEndpoint{svm: svm, kind: endpointVolume, name: afterSvm}, nil
}

// parseReplicationPaths parses both endpoint paths and requires them to be of the same kind.
func parseReplicationPaths(sourcePath, destinationPath string) (replicationEndpoint, replicationEndpoint, error) {
	source, err := parseReplicationPath(sourcePath, "source.path")
	if err != nil {
		return replicationEndpoint{}, replicationEndpoint{}, err
	}
	destination, err := parseReplicationPath(destinationPath, "destination.path")
	if err != nil {
		return replicationEndpoint{}, replicationEndpoint{}, err
	}
	if source.kind != destination.kind {
		return replicationEndpoint{}, replicationEndpoint{}, fmt.Errorf("source.path is a %s endpoint but destination.path is a %s endpoint; both must be the same kind",
			strings.ReplaceAll(string(source.kind), "_", " "), strings.ReplaceAll(string(destination.kind), "_", " "))
	}
	return source, destination, nil
}

// findUnregisteredSource reports whether sourceSVM is not on the destination cluster but is
// reachable through an SVM peer of destinationSVM. It returns the peer cluster's ONTAP name and
// the matching peer records, or an empty name when the source SVM is local or not peered, so the
// regular preflight reports it.
func findUnregisteredSource(ctx context.Context, client *rest.Client, destinationSVM, sourceSVM string) (string, []rest.SVMPeer, error) {
	found, err := client.FindReplicationSVM(ctx, sourceSVM)
	if err != nil || found {
		// A query error is reported by the regular preflight, which repeats this lookup.
		return "", nil, nil // nolint:nilerr
	}
	peers, err := client.GetSVMPeers(ctx, destinationSVM, "", sourceSVM)
	if err != nil {
		return "", nil, fmt.Errorf("could not check whether source SVM %q is peered with destination SVM %q: %w", sourceSVM, destinationSVM, err)
	}
	var clusters []string
	for _, peer := range peers {
		if name := peer.Peer.Cluster.Name; name != "" && !slices.ContainsFunc(clusters, func(c string) bool { return strings.EqualFold(c, name) }) {
			clusters = append(clusters, name)
		}
	}
	switch len(clusters) {
	case 0:
		return "", nil, nil
	case 1:
		return clusters[0], peers, nil
	default:
		return "", nil, fmt.Errorf("source SVM %q is peered with destination SVM %q from more than one cluster (%s); set source_cluster_name to a registered cluster",
			sourceSVM, destinationSVM, strings.Join(clusters, ", "))
	}
}

// sourceLookup says where the source SVM is when source_cluster_name was omitted and the source
// SVM is not on the destination cluster. Both fields are empty when it is local or not peered.
type sourceLookup struct {
	// registered is the registered cluster the source SVM is on.
	registered string
	// unregistered is the cluster peer name of a source cluster that is not registered.
	unregistered string
	peers        []rest.SVMPeer
}

// lookUpOmittedSource finds the source SVM's cluster through the destination SVM's peer. It is
// shared by validate_replication and create_snapmirror so both reach the same answer.
func (a *App) lookUpOmittedSource(ctx context.Context, destinationClient *rest.Client, destinationCanonical string, args validateReplicationArgs) (sourceLookup, error) {
	if args.sourceSVM == "" || strings.EqualFold(args.sourceSVM, args.destinationSVM) {
		return sourceLookup{}, nil
	}
	peerCluster, peers, err := findUnregisteredSource(ctx, destinationClient, args.destinationSVM, args.sourceSVM)
	if err != nil || peerCluster == "" {
		return sourceLookup{}, err
	}
	registered, err := a.findRegisteredPeerCluster(ctx, destinationClient, peerCluster, destinationCanonical)
	if err != nil {
		return sourceLookup{}, err
	}
	if registered != "" {
		return sourceLookup{registered: registered}, nil
	}
	return sourceLookup{unregistered: peerCluster, peers: peers}, nil
}

// withSourceLookup returns the preflight arguments for the source that lookup found: the full
// cross-cluster arguments for a registered cluster, or destination-only ones for an unregistered one.
func withSourceLookup(args validateReplicationArgs, lookup sourceLookup, params tool.ValidateReplicationParams) (validateReplicationArgs, error) {
	switch {
	case lookup.registered != "":
		params.SourceCluster = lookup.registered
		found, err := newValidateReplication(params)
		if err != nil {
			return validateReplicationArgs{}, err
		}
		found.discoveredSourceCluster = lookup.registered
		return found, nil
	case lookup.unregistered != "":
		args.unregisteredSourceCluster = lookup.unregistered
		args.unregisteredSourcePeers = lookup.peers
	}
	return args, nil
}

// registeredClusterLookupTimeout bounds each registered cluster's identity lookup while
// matching a cluster peer, so an unreachable cluster cannot hold the destination lock for long.
var registeredClusterLookupTimeout = 10 * time.Second

// findRegisteredPeerCluster returns the registered cluster that the destination knows as cluster
// peer peerName, or "" when none matches. It compares each registered cluster's ONTAP name with
// the peer name and with the peer's remote name, since the two differ after a rename. Clusters
// that cannot be reached are skipped.
func (a *App) findRegisteredPeerCluster(ctx context.Context, destinationClient *rest.Client, peerName, destinationCanonical string) (string, error) {
	var candidates []string
	for name := range a.cfg.Pollers {
		if !strings.EqualFold(name, destinationCanonical) {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return "", nil
	}
	sort.Strings(candidates)

	names := []string{peerName}
	// Without the remote name a renamed registered cluster is missed, and the create falls back
	// to the destination-only checks for an unregistered source.
	if remoteName, err := destinationClient.GetClusterPeerRemoteName(ctx, peerName); err == nil && remoteName != "" {
		names = append(names, remoteName)
	}

	// Look the candidates up in parallel, each with a short timeout: this runs while the caller
	// holds the destination lock. Successful lookups are cached by getClusterRemote.
	matched := make([]bool, len(candidates))
	var wg sync.WaitGroup
	for i, candidate := range candidates {
		wg.Go(func() {
			lookupCtx, cancel := context.WithTimeout(ctx, registeredClusterLookupTimeout)
			defer cancel()
			remote, err := a.getClusterRemote(lookupCtx, candidate)
			if err != nil || remote.Name == "" {
				return
			}
			matched[i] = slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, remote.Name) })
		})
	}
	wg.Wait()
	var matches []string
	for i, candidate := range candidates {
		if matched[i] {
			matches = append(matches, candidate)
		}
	}
	switch len(matches) {
	case 0:
		return "", nil
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("cluster peer %s matches more than one registered cluster (%s); set source_cluster_name", peerName, strings.Join(matches, ", "))
	}
}

type replicationPreflight struct {
	response          ValidateReplicationResponse
	sourceClusterName string
	existing          *rest.ReplicationRelationship
}

func (a *App) ValidateReplication(ctx context.Context, _ *mcp.CallToolRequest, p tool.ValidateReplicationParams) (*mcp.CallToolResult, ValidateReplicationResponse, error) {
	empty := ValidateReplicationResponse{}
	args, err := newValidateReplication(p)
	if err != nil {
		return errorResult(err), empty, nil
	}

	sourceCanonical, ok := a.resolveCluster(args.sourceCluster)
	if !ok {
		err := fmt.Errorf("cluster %s not found", args.sourceCluster)
		return errorResult(err), empty, err
	}
	destinationCanonical, ok := a.resolveCluster(args.destinationCluster)
	if !ok {
		err := fmt.Errorf("cluster %s not found", args.destinationCluster)
		return errorResult(err), empty, err
	}

	lockedClusters := []string{sourceCanonical, destinationCanonical}
	if sourceCanonical == destinationCanonical {
		lockedClusters = lockedClusters[:1]
	}
	sort.Strings(lockedClusters)
	sourceClient, err := a.getClient(sourceCanonical)
	if err != nil {
		return errorResult(err), empty, err
	}
	destinationClient, err := a.getClient(destinationCanonical)
	if err != nil {
		return errorResult(err), empty, err
	}

	for _, cluster := range lockedClusters {
		a.locks.RLock(cluster)
	}
	defer func() {
		for _, lockedCluster := range slices.Backward(lockedClusters) {
			a.locks.RUnlock(lockedCluster)
		}
	}()

	if args.sourceClusterOmitted {
		lookup, err := a.lookUpOmittedSource(ctx, destinationClient, destinationCanonical, args)
		if err != nil {
			return errorResult(err), empty, nil
		}
		if lookup.registered != "" {
			// The destination lock is already held; readers do not block each other, and
			// writers only TryLock, so waiting here cannot deadlock.
			a.locks.RLock(lookup.registered)
			defer a.locks.RUnlock(lookup.registered)
			sourceCanonical = lookup.registered
			if sourceClient, err = a.getClient(sourceCanonical); err != nil {
				return errorResult(err), empty, err
			}
		}
		if args, err = withSourceLookup(args, lookup, p); err != nil {
			return errorResult(err), empty, nil
		}
	}

	preflight := a.checkReplication(ctx, args, sourceCanonical, destinationCanonical, sourceClient, destinationClient)
	return nil, preflight.response, nil
}

func (a *App) checkReplication(
	ctx context.Context,
	args validateReplicationArgs,
	sourceCanonical, destinationCanonical string,
	sourceClient, destinationClient *rest.Client,
) replicationPreflight {
	out := replicationPreflight{
		response: ValidateReplicationResponse{
			Checks:               make([]ReplicationCheck, 0, 12),
			MissingPrerequisites: []string{},
		},
	}
	addCheck := func(check ReplicationCheck) {
		out.response.Checks = append(out.response.Checks, check)
		if !check.Passed {
			out.response.MissingPrerequisites = append(out.response.MissingPrerequisites, check.Message)
		}
	}

	if args.discoveredSourceCluster != "" {
		addCheck(ReplicationCheck{
			Name:       "source_cluster",
			Scope:      "source",
			Passed:     true,
			Verifiable: true,
			Message: fmt.Sprintf("source_cluster_name was not set; source SVM %q was found through its SVM peer on registered cluster %s, so the full cross-cluster checks ran against that cluster",
				args.sourceSVM, args.discoveredSourceCluster),
		})
	}
	remoteSource := args.unregisteredSourceCluster != ""
	sameCluster := sourceCanonical == destinationCanonical && !remoteSource
	var sourceRemote, destinationRemote ontap.Remote
	var sourceInfoErr, destinationInfoErr, sourcePeerErr, destinationPeerErr error
	var sourcePeers, destinationPeers []rest.ClusterPeer
	switch {
	case remoteSource:
		out.sourceClusterName = args.unregisteredSourceCluster
		addCheck(ReplicationCheck{
			Name:       "source_cluster",
			Scope:      "source",
			Passed:     true,
			Verifiable: true,
			Message: fmt.Sprintf("source SVM %q is on cluster %s, which is not registered; source SVM, source volume, intercluster LIF, cluster peer and version checks were skipped and ONTAP validates them when the relationship is created. Register the source cluster and set source_cluster_name for a full preflight",
				args.sourceSVM, args.unregisteredSourceCluster),
		})
	case sameCluster:
		sourceRemote, sourceInfoErr = sourceClient.GetClusterInfo(ctx)
		destinationRemote, destinationInfoErr = sourceRemote, sourceInfoErr
		out.sourceClusterName = sourceRemote.Name
		addCheck(clusterInfoCheck("cluster", sourceCanonical, sourceRemote, sourceInfoErr))
		addCheck(ReplicationCheck{
			Name:       "cluster_topology",
			Scope:      "same_cluster",
			Passed:     true,
			Verifiable: true,
			Message:    "source and destination are on the same cluster; intercluster LIF and cluster-peer checks are not required",
		})
	default:
		sourceLIFs, sourceLIFErr := sourceClient.GetInterclusterLIFs(ctx)
		sourceNodeCount, sourceNodeErr := sourceClient.GetNodeCount(ctx)
		addCheck(interclusterLIFCheck("source", sourceCanonical, sourceLIFs, sourceNodeCount, errors.Join(sourceLIFErr, sourceNodeErr)))
		destinationLIFs, destinationLIFErr := destinationClient.GetInterclusterLIFs(ctx)
		destinationNodeCount, destinationNodeErr := destinationClient.GetNodeCount(ctx)
		addCheck(interclusterLIFCheck("destination", destinationCanonical, destinationLIFs, destinationNodeCount, errors.Join(destinationLIFErr, destinationNodeErr)))

		sourceRemote, sourceInfoErr = sourceClient.GetClusterInfo(ctx)
		addCheck(clusterInfoCheck("source", sourceCanonical, sourceRemote, sourceInfoErr))
		destinationRemote, destinationInfoErr = destinationClient.GetClusterInfo(ctx)
		addCheck(clusterInfoCheck("destination", destinationCanonical, destinationRemote, destinationInfoErr))
		out.sourceClusterName = sourceRemote.Name // replaced by the destination's peer name below when known

		sourcePeerName := destinationRemote.Name
		if sourcePeerName == "" {
			sourcePeerName = destinationCanonical
		}
		destinationPeerName := sourceRemote.Name
		if destinationPeerName == "" {
			destinationPeerName = sourceCanonical
		}
		sourcePeers, sourcePeerErr = sourceClient.GetClusterPeers(ctx, sourcePeerName)
		addCheck(clusterPeerCheck("source", sourceCanonical, sourcePeerName, sourcePeers, sourcePeerErr))
		destinationPeers, destinationPeerErr = destinationClient.GetClusterPeers(ctx, destinationPeerName)
		addCheck(clusterPeerCheck("destination", destinationCanonical, destinationPeerName, destinationPeers, destinationPeerErr))
		// The destination knows the source by its cluster peer name, which can differ from the
		// source's own name after a rename; ONTAP expects that name in source.cluster.name.
		//nolint:gosec // G602 false positive: guarded slice access.
		if len(destinationPeers) == 1 && destinationPeers[0].Name != "" {
			out.sourceClusterName = destinationPeers[0].Name
		}
	}

	if args.checkSVMPeer && remoteSource {
		addCheck(svmPeerCheck("destination", destinationCanonical, args.destinationSVM, args.sourceSVM, args.unregisteredSourcePeers, nil))
	} else if args.checkSVMPeer {
		sourcePeerClusterName := destinationRemote.Name
		destinationPeerClusterName := sourceRemote.Name
		if sameCluster {
			sourcePeerClusterName = sourceRemote.Name
			destinationPeerClusterName = sourceRemote.Name
		}

		//nolint:gosec // G602 false positive: guarded slice access.
		if len(sourcePeers) == 1 && sourcePeers[0].Name != "" {
			sourcePeerClusterName = sourcePeers[0].Name
		}
		//nolint:gosec // G602 false positive: guarded slice access.
		if len(destinationPeers) == 1 && destinationPeers[0].Name != "" {
			destinationPeerClusterName = destinationPeers[0].Name
		}
		// Without the peer cluster's name the lookup would match a same-named SVM on any
		// cluster, so the SVM peer cannot be verified.
		if sourcePeerClusterName == "" {
			addCheck(unknownPeerClusterCheck("source", sourceCanonical, args.sourceSVM, args.destinationSVM))
		} else {
			sourceSVMPeers, sourceSVMPeerErr := sourceClient.GetSVMPeers(ctx, args.sourceSVM, sourcePeerClusterName, args.destinationSVM)
			addCheck(svmPeerCheck("source", sourceCanonical, args.sourceSVM, args.destinationSVM, sourceSVMPeers, sourceSVMPeerErr))
		}
		if destinationPeerClusterName == "" {
			addCheck(unknownPeerClusterCheck("destination", destinationCanonical, args.destinationSVM, args.sourceSVM))
		} else {
			destinationSVMPeers, destinationSVMPeerErr := destinationClient.GetSVMPeers(ctx, args.destinationSVM, destinationPeerClusterName, args.sourceSVM)
			addCheck(svmPeerCheck("destination", destinationCanonical, args.destinationSVM, args.sourceSVM, destinationSVMPeers, destinationSVMPeerErr))
		}
	}

	if args.sourceSVM != "" && !remoteSource {
		found, queryErr := sourceClient.FindReplicationSVM(ctx, args.sourceSVM)
		addCheck(replicationSVMCheck("source", sourceCanonical, args.sourceSVM, found, queryErr))
	}
	if args.destinationSVM != "" {
		found, queryErr := destinationClient.FindReplicationSVM(ctx, args.destinationSVM)
		addCheck(replicationSVMCheck("destination", destinationCanonical, args.destinationSVM, found, queryErr))
	}

	// The version check is added after the policy check, because a sync policy is not covered by
	// the bundled asynchronous XDP matrix. The request order to ONTAP is unchanged.
	var versionCheck *ReplicationCheck
	switch {
	case remoteSource:
		// The source cluster is not registered, so its version cannot be read.
	case sameCluster:
		versionCheck = &ReplicationCheck{
			Name:       "version_compatibility",
			Scope:      "same_cluster",
			Passed:     true,
			Verifiable: true,
			Message:    "source and destination share the same ONTAP cluster; intercluster version compatibility is not applicable",
		}
	case sourceInfoErr != nil || destinationInfoErr != nil:
		versionCheck = &ReplicationCheck{
			Name:       "version_compatibility",
			Scope:      "source_to_destination",
			Verifiable: false,
			Message:    "asynchronous XDP version compatibility could not be verified because cluster version information is unavailable",
		}
	default:
		compatibility := checkXDPCompatibility(sourceRemote, destinationRemote)
		out.response.SourceVersion = compatibility.SourceRelease
		out.response.DestinationVersion = compatibility.DestinationRelease
		versionCheck = &ReplicationCheck{
			Name:       "version_compatibility",
			Scope:      "source_to_destination",
			Passed:     compatibility.Compatible,
			Verifiable: compatibility.Known,
			Message:    compatibility.Reason,
		}
	}

	if args.endpointKind != "" && args.endpointKind != endpointVolume {
		addCheck(ReplicationCheck{
			Name:       "endpoint_type",
			Scope:      "source_to_destination",
			Passed:     true,
			Verifiable: true,
			Message: fmt.Sprintf("source and destination are %s endpoints; volume existence, state, type and size checks apply only to volume endpoints and were skipped. ONTAP validates the endpoints when the relationship is created",
				strings.ReplaceAll(string(args.endpointKind), "_", " ")),
		})
	}

	var sourceVolume rest.ReplicationVolume
	var sourceVolumeFound bool
	if args.sourceVolume != "" && !remoteSource {
		var queryErr error
		sourceVolume, sourceVolumeFound, queryErr = sourceClient.FindReplicationVolume(ctx, args.sourceSVM, args.sourceVolume)
		check := ReplicationCheck{Name: "source_volume", Scope: "source", Verifiable: queryErr == nil}
		switch {
		case queryErr != nil:
			check.Message = fmt.Sprintf("could not verify source volume %s:%s: %v", args.sourceSVM, args.sourceVolume, queryErr)
		case !sourceVolumeFound:
			check.Message = fmt.Sprintf("source volume %s:%s was not found", args.sourceSVM, args.sourceVolume)
		case sourceVolume.State == "" || sourceVolume.Type == "":
			check.Verifiable = false
			check.Message = fmt.Sprintf("source volume %s:%s did not include its state or type", args.sourceSVM, args.sourceVolume)
		case !strings.EqualFold(sourceVolume.State, "online"):
			check.Message = fmt.Sprintf("source volume %s:%s is not online (state=%s)", args.sourceSVM, args.sourceVolume, sourceVolume.State)
		case !strings.EqualFold(sourceVolume.Type, "rw") && !strings.EqualFold(sourceVolume.Type, "dp"):
			check.Message = fmt.Sprintf("source volume %s:%s has an unsupported replication source type %q", args.sourceSVM, args.sourceVolume, sourceVolume.Type)
		case sourceVolume.Size <= 0:
			check.Verifiable = false
			check.Message = fmt.Sprintf("source volume %s:%s has no verifiable size", args.sourceSVM, args.sourceVolume)
		default:
			check.Passed = true
			check.Message = fmt.Sprintf("source volume %s:%s exists, is online, and has a replication-capable type", args.sourceSVM, args.sourceVolume)
		}
		addCheck(check)
	}
	// The destination check is added after the relationship lookup: a broken-off relationship
	// leaves its destination as an rw volume, which is expected when that relationship is reused.
	var destinationCheck *ReplicationCheck
	destinationIsRW := false
	if args.destinationVolume != "" {
		destinationVolume, found, queryErr := destinationClient.FindReplicationVolume(ctx, args.destinationSVM, args.destinationVolume)
		check := ReplicationCheck{Name: "destination_volume", Scope: "destination", Verifiable: queryErr == nil}
		switch {
		case queryErr != nil:
			check.Message = fmt.Sprintf("could not verify destination volume %s:%s: %v", args.destinationSVM, args.destinationVolume, queryErr)
		case !found:
			check.Message = fmt.Sprintf("destination volume %s:%s was not found", args.destinationSVM, args.destinationVolume)
		case destinationVolume.State == "" || destinationVolume.Type == "":
			check.Verifiable = false
			check.Message = fmt.Sprintf("destination volume %s:%s did not include its state or type", args.destinationSVM, args.destinationVolume)
		case !strings.EqualFold(destinationVolume.State, "online"):
			check.Message = fmt.Sprintf("destination volume %s:%s is not online (state=%s)", args.destinationSVM, args.destinationVolume, destinationVolume.State)
		case !strings.EqualFold(destinationVolume.Type, "dp"):
			destinationIsRW = strings.EqualFold(destinationVolume.Type, "rw")
			check.Message = fmt.Sprintf("destination volume %s:%s is not a data-protection volume (type=%s)", args.destinationSVM, args.destinationVolume, destinationVolume.Type)
		case destinationVolume.Size <= 0:
			check.Verifiable = false
			check.Message = fmt.Sprintf("destination volume %s:%s has no verifiable size", args.destinationSVM, args.destinationVolume)
		case sourceVolumeFound && destinationVolume.Size < sourceVolume.Size && autosizeGrows(destinationVolume.Autosize.Mode):
			// A data-protection destination with autosize grows to follow the source during transfers.
			check.Passed = true
			check.Message = fmt.Sprintf("destination volume %s:%s exists, is online, and is a suitable data-protection volume; it is smaller than the source (%d < %d bytes) but autosize mode %s lets it grow during transfers",
				args.destinationSVM, args.destinationVolume, destinationVolume.Size, sourceVolume.Size, destinationVolume.Autosize.Mode)
		case sourceVolumeFound && destinationVolume.Size < sourceVolume.Size:
			mode := destinationVolume.Autosize.Mode
			if mode == "" {
				mode = "unknown"
			}
			check.Message = fmt.Sprintf("destination volume %s:%s is smaller than the source volume (%d < %d bytes) and autosize mode is %s; resize it or enable autosize grow",
				args.destinationSVM, args.destinationVolume, destinationVolume.Size, sourceVolume.Size, mode)
		default:
			check.Passed = true
			check.Message = fmt.Sprintf("destination volume %s:%s exists, is online, and is a suitable data-protection volume", args.destinationSVM, args.destinationVolume)
		}
		destinationCheck = &check
	}

	if args.destinationPath != "" {
		relationship, found, queryErr := destinationClient.FindReplicationRelationship(ctx, args.destinationPath)
		check := ReplicationCheck{Name: "existing_relationship", Scope: "destination", Verifiable: queryErr == nil}
		switch {
		case queryErr != nil:
			check.Message = fmt.Sprintf("could not verify existing SnapMirror relationship for %s: %v", args.destinationPath, queryErr)
		case !found:
			check.Passed = true
			check.Message = "no existing SnapMirror relationship uses the requested destination"
		default:
			out.existing = &relationship
			check.Passed, check.Verifiable, check.Message = compareExistingRelationship(relationship, args, sameCluster, out.sourceClusterName)
		}
		if destinationCheck != nil && destinationIsRW && check.Passed && out.existing != nil &&
			strings.EqualFold(out.existing.State, "broken_off") {
			destinationCheck.Passed = true
			destinationCheck.Message = fmt.Sprintf("destination volume %s:%s is a read-write volume because its matching SnapMirror relationship is broken off; resync turns it back into a data-protection volume",
				args.destinationSVM, args.destinationVolume)
		}
		if destinationCheck != nil {
			addCheck(*destinationCheck)
			destinationCheck = nil
		}
		addCheck(check)
	}
	if destinationCheck != nil {
		addCheck(*destinationCheck)
	}

	// nonAsyncPolicy is "synchronous" or "continuous" when the policy is not covered by the
	// bundled asynchronous XDP matrix: sync policies, and continuous policies used for S3.
	nonAsyncPolicy := ""
	if args.policyName != "" {
		policy, found, queryErr := destinationClient.FindReplicationPolicy(ctx, args.policyName, args.destinationSVM)
		check := ReplicationCheck{Name: "snapmirror_policy", Scope: "destination", Verifiable: queryErr == nil}
		switch {
		case queryErr != nil:
			check.Message = fmt.Sprintf("could not verify SnapMirror policy %q on destination cluster %s: %v", args.policyName, destinationCanonical, queryErr)
		case !found:
			if args.destinationSVM != "" {
				check.Message = fmt.Sprintf("SnapMirror policy %q was not found on destination SVM %s or at cluster scope on destination cluster %s", args.policyName, args.destinationSVM, destinationCanonical)
			} else {
				check.Message = fmt.Sprintf("cluster-scoped SnapMirror policy %q was not found on destination cluster %s", args.policyName, destinationCanonical)
			}
		case policy.Type == "":
			check.Verifiable = false
			check.Message = fmt.Sprintf("SnapMirror policy %q did not include its type", args.policyName)
		case strings.EqualFold(policy.Type, "async"):
			check.Passed = true
			check.Message = fmt.Sprintf("asynchronous SnapMirror policy %q exists on destination cluster %s", args.policyName, destinationCanonical)
		case strings.EqualFold(policy.Type, "sync"):
			nonAsyncPolicy = "synchronous"
			check.Passed = true
			check.Message = fmt.Sprintf("synchronous SnapMirror policy %q exists on destination cluster %s (sync_type=%s)", args.policyName, destinationCanonical, policy.SyncType)
		case strings.EqualFold(policy.Type, "continuous"):
			nonAsyncPolicy = "continuous"
			check.Passed = true
			check.Message = fmt.Sprintf("continuous SnapMirror policy %q exists on destination cluster %s", args.policyName, destinationCanonical)
		default:
			check.Message = fmt.Sprintf("SnapMirror policy %q has unsupported type %q; expected async, sync or continuous", args.policyName, policy.Type)
		}
		addCheck(check)
	}

	if versionCheck != nil {
		if nonAsyncPolicy != "" && versionCheck.Scope == "source_to_destination" {
			// The bundled matrix covers asynchronous volume XDP only, so it says nothing about
			// sync or continuous (S3) replication.
			versionCheck = &ReplicationCheck{
				Name:       "version_compatibility",
				Scope:      "source_to_destination",
				Passed:     true,
				Verifiable: true,
				Message: fmt.Sprintf("policy %q is %s; the bundled asynchronous XDP compatibility matrix does not apply, so ONTAP version compatibility was not checked and ONTAP validates it when the relationship is created",
					args.policyName, nonAsyncPolicy),
			}
		}
		addCheck(*versionCheck)
	}

	out.response.CanReplicate = len(out.response.MissingPrerequisites) == 0
	if out.response.CanReplicate {
		out.response.Message = "All prerequisites are satisfied; SnapMirror replication is possible."
	} else {
		out.response.Message = "SnapMirror replication prerequisites are not satisfied: " + strings.Join(out.response.MissingPrerequisites, "; ")
	}
	return out
}

// compareExistingRelationship decides whether an existing relationship on the requested
// destination matches the request. A known difference in source, destination, source cluster or
// policy is a conflict even when other details are missing; only when nothing known differs do
// missing details make the comparison unverifiable, and all of them are named.
func compareExistingRelationship(rel rest.ReplicationRelationship, args validateReplicationArgs, sameCluster bool, sourceClusterName string) (bool, bool, string) {
	var missing, differs []string
	compare := func(what, got, want string) {
		switch {
		case got == "":
			missing = append(missing, what)
		case !strings.EqualFold(got, want):
			differs = append(differs, what)
		}
	}
	compare("source path", rel.Source.Path, args.sourcePath)
	compare("destination path", rel.Destination.Path, args.destinationPath)
	if args.policyName != "" {
		compare("policy", rel.Policy.Name, args.policyName)
	}
	switch {
	case !sameCluster && sourceClusterName == "":
		missing = append(missing, "requested source cluster name")
	case !sameCluster:
		compare("source cluster", rel.Source.Cluster.Name, sourceClusterName)
	case rel.Source.Cluster.Name != "" && sourceClusterName != "" && !strings.EqualFold(rel.Source.Cluster.Name, sourceClusterName):
		// A same-cluster request against a relationship whose source is on another cluster.
		differs = append(differs, "source cluster")
	}

	switch {
	case len(differs) > 0:
		return false, true, fmt.Sprintf("destination %s already has a conflicting SnapMirror relationship (different %s; existing source=%s, destination=%s, source_cluster=%s, policy=%s)",
			args.destinationPath, strings.Join(differs, ", "), rel.Source.Path, rel.Destination.Path, rel.Source.Cluster.Name, rel.Policy.Name)
	case len(missing) > 0:
		verb := "are"
		if len(missing) == 1 {
			verb = "is"
		}
		return false, false, fmt.Sprintf("could not compare the existing SnapMirror relationship on %s with the request because the %s %s missing",
			args.destinationPath, strings.Join(missing, ", "), verb)
	default:
		return true, true, "a matching SnapMirror relationship already exists for the requested source, destination, and policy; " + existingRelationshipStatus(rel)
	}
}

// snapMirrorOperationHint says how to run a SnapMirror operation on the existing relationship:
// modify_snapmirror, registered in the default multiplex tool mode, takes the operation inside
// snapmirror_update; legacyTool is the equivalent in legacy tool mode.
func snapMirrorOperationHint(operation, legacyTool string) string {
	return fmt.Sprintf(`call modify_snapmirror with operation "update" and snapmirror_update.snapmirror_operation %q (in legacy tool mode, %s)`, operation, legacyTool)
}

func existingRelationshipStatus(rel rest.ReplicationRelationship) string {
	state := strings.ToLower(rel.State)
	var status string
	switch state {
	case "snapmirrored", "in_sync":
		status = fmt.Sprintf("it is replicating (state=%s)", state)
	case "uninitialized":
		status = "it is not initialized yet (state=uninitialized); " + snapMirrorOperationHint("initialize", "initialize_snapmirror") + " to start the baseline transfer"
	case "broken_off":
		status = "it is broken off (state=broken_off) and is not replicating; " + snapMirrorOperationHint("resync", "resync_snapmirror") + " to resume replication. Resync discards destination changes made since the break"
	case "paused":
		status = "it is paused (state=paused, quiesced); " + snapMirrorOperationHint("resume", "update_snapmirror with state snapmirrored") + " to resume replication"
	case "out_of_sync", "synchronizing":
		status = fmt.Sprintf("it is a synchronous relationship that is not in sync (state=%s); ONTAP resynchronizes it automatically, so check its health before relying on it", state)
	case "":
		status = "ONTAP did not report its state"
	default:
		status = "its state is " + state
	}
	if rel.Healthy != nil && !*rel.Healthy {
		var reasons []string
		for _, r := range rel.UnhealthyReason {
			if r.Message != "" {
				reasons = append(reasons, r.Message)
			}
		}
		if len(reasons) > 0 {
			status += "; it is unhealthy: " + strings.Join(reasons, "; ")
		} else {
			status += "; it is unhealthy"
		}
	}
	return status
}

func autosizeGrows(mode string) bool {
	return strings.EqualFold(mode, "grow") || strings.EqualFold(mode, "grow_shrink")
}

func replicationSVMCheck(scope, cluster, svm string, found bool, err error) ReplicationCheck {
	check := ReplicationCheck{Name: scope + "_svm", Scope: scope, Verifiable: err == nil}
	switch {
	case err != nil:
		check.Message = fmt.Sprintf("could not verify %s SVM %q on cluster %s: %v", scope, svm, cluster, err)
	case !found:
		check.Message = fmt.Sprintf("%s SVM %q was not found on cluster %s", scope, svm, cluster)
	default:
		check.Passed = true
		check.Message = fmt.Sprintf("%s SVM %q exists on cluster %s", scope, svm, cluster)
	}
	return check
}

func clusterInfoCheck(scope, cluster string, remote ontap.Remote, err error) ReplicationCheck {
	check := ReplicationCheck{Name: "cluster_info", Scope: scope, Verifiable: err == nil}
	if err != nil {
		check.Message = fmt.Sprintf("could not query cluster information for %s cluster %s: %v", scope, cluster, err)
		return check
	}
	if strings.TrimSpace(remote.Name) == "" {
		check.Verifiable = false
		check.Message = fmt.Sprintf("cluster information for %s cluster %s did not include its ONTAP cluster name", scope, cluster)
		return check
	}
	check.Passed = true
	check.Message = fmt.Sprintf("%s cluster identity is %s", scope, remote.Name)
	return check
}

func interclusterLIFCheck(scope, cluster string, lifs []rest.InterclusterLIF, nodeCount int, err error) ReplicationCheck {
	check := ReplicationCheck{Name: "intercluster_lifs", Scope: scope, Verifiable: err == nil}
	if err != nil {
		check.Message = fmt.Sprintf("could not query intercluster LIFs on %s cluster %s: %v", scope, cluster, err)
		return check
	}
	if len(lifs) == 0 {
		check.Message = fmt.Sprintf("%s cluster %s has no intercluster LIFs", scope, cluster)
		return check
	}
	var unavailable, lifHomeNodeNames []string
	for _, lif := range lifs {
		if !lif.Enabled || !strings.EqualFold(lif.State, "up") {
			unavailable = append(unavailable, fmt.Sprintf("%s (enabled=%t, state=%s)", lif.Name, lif.Enabled, lif.State))
			continue
		}
		if !slices.Contains(lifHomeNodeNames, lif.Location.HomeNode.Name) {
			lifHomeNodeNames = append(lifHomeNodeNames, lif.Location.HomeNode.Name)
		}
	}
	availableLifs := len(lifs) - len(unavailable)
	if availableLifs == 0 {
		check.Message = fmt.Sprintf("%s cluster %s has intercluster LIFs that are not enabled and up: %s", scope, cluster, strings.Join(unavailable, ", "))
		return check
	}

	if len(lifHomeNodeNames) < nodeCount {
		check.Message = fmt.Sprintf("%s cluster %s has enabled and up intercluster LIFs on only %d of %d node(s); every node needs at least one enabled and up intercluster LIF, otherwise volumes on that node cannot be replicated",
			scope, cluster, len(lifHomeNodeNames), nodeCount)
		if len(unavailable) > 0 {
			check.Message += "; LIFs not enabled and up: " + strings.Join(unavailable, ", ")
		}
		return check
	}

	check.Passed = true
	check.Message = fmt.Sprintf("%s cluster %s has an enabled and up intercluster LIF on all %d node(s)", scope, cluster, nodeCount)
	if len(unavailable) > 0 {
		check.Message += "; other LIFs on those nodes are not enabled and up: " + strings.Join(unavailable, ", ")
	}
	return check
}

func clusterPeerCheck(scope, cluster, peerName string, peers []rest.ClusterPeer, err error) ReplicationCheck {
	check := ReplicationCheck{Name: "cluster_peer", Scope: scope, Verifiable: err == nil}
	if err != nil {
		check.Message = fmt.Sprintf("could not query cluster peer %s from %s cluster %s: %v", peerName, scope, cluster, err)
		return check
	}
	if len(peers) == 0 {
		check.Message = fmt.Sprintf("%s cluster %s has no cluster peer relationship with %s", scope, cluster, peerName)
		return check
	}
	if len(peers) != 1 {
		check.Message = fmt.Sprintf("%s cluster %s returned %d cluster peer relationships for %s", scope, cluster, len(peers), peerName)
		return check
	}
	if !strings.EqualFold(peers[0].Status.State, "available") {
		check.Message = fmt.Sprintf("cluster peer %s on %s cluster %s is not available (state=%s)", peerName, scope, cluster, peers[0].Status.State)
		return check
	}
	check.Passed = true
	check.Message = fmt.Sprintf("cluster peer %s is available on %s cluster %s", peerName, scope, cluster)
	return check
}

func unknownPeerClusterCheck(scope, cluster, localSVM, peerSVM string) ReplicationCheck {
	return ReplicationCheck{
		Name:       "svm_peer",
		Scope:      scope,
		Verifiable: false,
		Message: fmt.Sprintf("could not verify SVM peer %s to %s on %s cluster %s because the peer cluster's name is unknown",
			localSVM, peerSVM, scope, cluster),
	}
}

func svmPeerCheck(scope, cluster, localSVM, peerSVM string, peers []rest.SVMPeer, err error) ReplicationCheck {
	check := ReplicationCheck{Name: "svm_peer", Scope: scope, Verifiable: err == nil}
	if err != nil {
		check.Message = fmt.Sprintf("could not query SVM peer %s to %s on %s cluster %s: %v", localSVM, peerSVM, scope, cluster, err)
		return check
	}
	if len(peers) == 0 {
		check.Message = fmt.Sprintf("%s cluster %s has no SVM peer relationship from %s to %s", scope, cluster, localSVM, peerSVM)
		return check
	}
	if len(peers) != 1 {
		check.Message = fmt.Sprintf("%s cluster %s returned %d SVM peer relationships from %s to %s", scope, cluster, len(peers), localSVM, peerSVM)
		return check
	}
	if !strings.EqualFold(peers[0].State, "peered") {
		check.Message = fmt.Sprintf("SVM peer %s to %s on %s cluster %s is not peered (state=%s)", localSVM, peerSVM, scope, cluster, peers[0].State)
		return check
	}
	if !slices.Contains(peers[0].Applications, "snapmirror") {
		check.Message = fmt.Sprintf("SVM peer %s to %s on %s cluster %s is not having application as snapmirror (applications=%s)", localSVM, peerSVM, scope, cluster, peers[0].Applications)
		return check
	}
	check.Passed = true
	check.Message = fmt.Sprintf("SVM peer %s to %s is peered on %s cluster %s", localSVM, peerSVM, scope, cluster)
	return check
}
