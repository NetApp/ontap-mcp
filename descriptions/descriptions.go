package descriptions

const Instructions = `You are a NetApp storage infrastructure expert specializing in ONTAP storage management.

WORKFLOW — ALWAYS START HERE:
1. Call list_registered_clusters to get cluster names AND their ONTAP versions.
2. Use the cluster_name in all subsequent tool calls.
3. When calling describe_ontap_endpoint, compare each field/filter "since" value against the
   cluster's ontap_version — omit any field or filter introduced in a newer ONTAP version.

## Querying ONTAP data (read operations)
Use the swagger-catalog tools + ontap_get for any listing or read request:

  list_ontap_endpoints   → discover available REST paths (optionally filter by tag)
  search_ontap_endpoints → find paths by keyword (e.g. "snapshot", "lun", "nfs")
  describe_ontap_endpoint→ list fields, filters and path params for one path
  ontap_get              → execute the GET and return raw JSON results

Filter and fields syntax: see the ontap_get description.

## Write operations
Create/update/delete operations remain as dedicated typed tools
`

const ListClusters = `List all ONTAP clusters registered in the server configuration. Returns cluster names with ONTAP version and model (e.g. cdot, asar2, afx).
USE THIS FIRST: Always call this before any other tool to discover valid cluster names.`

const CreateVolume = `Create a volume on a cluster by cluster name. FlexVol is the default: aggregate_name is required on CDOT and must be omitted on AFX. Set style=flexgroup with aggregate_names for a FlexGroup on Unified NAS (AFF/FAS) only. FlexGroup is not supported on classic ASA; AFX omits aggregates; ASA r2 does not use create_volume (provision a storage unit instead).`
const UpdateVolume = `Update volume name, size, state, nfs export policy or tiering.policy of a volume on a cluster by cluster name.`
const DeleteVolume = `Delete a volume on a cluster by cluster name.`
const ModifyVolume = `Update or delete a volume on a cluster by cluster name.`

const CreateSnapshot = `Create a snapshot of a volume on a cluster by cluster name.`
const DeleteSnapshot = `Delete a snapshot of a volume on a cluster by cluster name.`
const RestoreSnapshot = `Restore a volume to a snapshot on a cluster by cluster name.`
const ModifySnapshot = `Restore or delete a snapshot of a volume on a cluster by cluster name.`

const CreateSnapshotPolicy = `Create a snapshot policy on a cluster by cluster name.`
const UpdateSnapshotPolicy = `Update a snapshot policy comment and enable/disable snapshot policy on a cluster by cluster name.`
const DeleteSnapshotPolicy = `Delete a snapshot policy on a cluster by cluster name.`
const ModifySnapshotPolicy = `Update or delete a snapshot policy on a cluster by cluster name.`
const CreateSchedule = `Create a cron schedule on a cluster by cluster name. Ex: 5 1 * * *, this cron expression indicates schedule would be triggered at 01:05 AM for every day`

const AddScheduleInSnapshotPolicy = `Add a schedule entry to an existing snapshot policy on a cluster by cluster name.`
const UpdateScheduleInSnapshotPolicy = `Update a schedule entry within an existing snapshot policy by specifying the snapshot count or SnapMirror label on a cluster, identified by its cluster name. At least one of the following parameters—snapshot count or SnapMirror label—must be provided.`
const RemoveScheduleInSnapshotPolicy = `Remove a schedule entry from an existing snapshot policy on a cluster by cluster name.`
const ModifyScheduleInSnapshotPolicy = `Update or remove a schedule entry in an existing snapshot policy on a cluster by cluster name. For operation "update", every changed field would be inside the snapshot_policy_schedule_update object, never at the top level.`

const ListQoSPolicies = `List QoS policies from an ONTAP cluster — includes both SVM-scoped and cluster-scoped (admin SVM) policies.

The response is split into two sections:
- svm_policies: policies scoped to a specific SVM
- cluster_policies: policies that govern every workload on the cluster, regardless of SVM

Cluster-scoped policies (cluster_policies) must ALWAYS be included in your response — never omit them, even when the user asks about a specific SVM.
When svm_name is provided, the response also includes a "message" field that explains both counts.

Units:
- Adaptive: expected_iops and peak_iops are in IOPS/TB. absolute_min_iops is in IOPS.
- Fixed: *_iops fields are in IOPS; *_mbps fields are in MB/s.`

const ValidateReplication = `Read-only preflight for a SnapMirror replication workflow between registered ONTAP clusters or SVMs.
This is a read-only diagnostic tool and makes only GET requests. It never creates or modifies LIFs, cluster peers, SVM peers, or SnapMirror relationships.
source_cluster_name and destination_cluster_name are required. source.path and destination.path are optional but must be supplied together, both of the same kind: <svm>:<volume>, <svm>: for SVM DR, <svm>:/cg/<name> for a consistency group, or <svm>:/bucket/<name> for an S3 bucket; policy_name is optional. source_svm and destination_svm must be supplied together if endpoint paths are omitted.
It verifies that each specified source and destination SVM exists. With endpoint paths, it also checks that the source and destination volumes exist and are online, the source volume has a supported replication type (rw or dp), the destination is a dp volume at least as large as the source or with autosize grow or grow_shrink, and the destination has no conflicting SnapMirror relationship. A supplied policy must exist on the destination SVM or at cluster scope and have type async, sync (including StrictSync and SnapMirror active sync) or continuous. A matching existing relationship passes, and its state and any needed initialize, resync or resume step are reported.
For different clusters, it checks intercluster LIF availability, reciprocal cluster peering, and directional ONTAP version compatibility using the bundled asynchronous XDP matrix; for a sync policy the matrix does not apply, so the version check is skipped and ONTAP validates it. SnapMirror requires a reciprocal SVM peer with the snapmirror application whenever the source and destination SVMs differ or are on different clusters; this is checked whenever SVMs are known, from endpoint paths or source_svm/destination_svm. With only cluster names, the SVM peer is not checked.
Call this tool before create_snapmirror when clusters or SVMs differ. Proceed only when can_replicate is true; stop if any check fails or is unverifiable.`

const CreateQoSPolicy = `Create a QoS policy on a cluster by cluster name.`
const UpdateQoSPolicy = `Update a QoS policy name, max throughput iops, min throughput iops, expected iops, peak iops and absolute min iops on a cluster by cluster name.`
const DeleteQoSPolicy = `Delete a QoS policy on a cluster by cluster name.`
const ModifyQoSPolicy = `Update or delete a QoS policy on a cluster by cluster name.`

const CreateNFSExportPolicy = `Create NFS Export policies on an SVM on a cluster by cluster name. svm_name is required.`
const UpdateNFSExportPolicy = `Update NFS Export policies name, client match, read only rules, read write rules on an SVM on a cluster by cluster name. ` + nfsExportPolicySVMRequired
const DeleteNFSExportPolicy = `Delete NFS Export policies on an SVM on a cluster by cluster name. ` + nfsExportPolicySVMRequired
const ModifyNFSExportPolicy = `Update or delete NFS Export policies on an SVM on a cluster by cluster name. ` + nfsExportPolicySVMRequired
const CreateNFSExportPolicyRules = `Create NFS Export policies rules on an SVM on a cluster by cluster name. ` + nfsExportPolicySVMRequired
const UpdateNFSExportPolicyRules = `Update NFS Export policies rules with client match, read only rules, read write rules on an SVM on a cluster by cluster name. ` + nfsExportPolicySVMRequired + ` ` + nfsExportPolicyRuleUnique
const DeleteNFSExportPolicyRules = `Delete NFS Export policies rules on an SVM on a cluster by cluster name. ` + nfsExportPolicySVMRequired + ` ` + nfsExportPolicyRuleUnique
const ModifyNFSExportPoliciesRule = `Update or delete NFS Export policies rules on an SVM on a cluster by cluster name. ` + nfsExportPolicySVMRequired + ` ` + nfsExportPolicyRuleUnique

const nfsExportPolicySVMRequired = `svm_name is required: export policy names are only unique within an SVM (every SVM has a "default" policy), so ask the user which SVM owns the policy instead of guessing.`
const nfsExportPolicyRuleUnique = `The old_client, old_ro_rule, and old_rw_rule values must match exactly one rule in the policy.`

const CreateCIFSShare = `Create CIFS share on a cluster by cluster name.`
const UpdateCIFSShare = `Update CIFS share path on a cluster by cluster name.`
const DeleteCIFSShare = `Delete CIFS share on a cluster by cluster name.`
const ModifyCIFSShare = `Update or delete a CIFS share on a cluster by cluster name.`

const CreateNFSService = `Create (enable) NFS service on an SVM. Allows configuring NFSv3, NFSv4.0, NFSv4.1, and NFSv4.2, plus pNFS, NFS session trunking, NFS over RDMA, and the NFSv4 ID mapping domain.`
const UpdateNFSService = `Update NFS service on an SVM. Toggle protocol versions (NFSv3, NFSv4.0, NFSv4.1, NFSv4.2), pNFS, NFS session trunking, NFS over RDMA, the NFSv4 ID mapping domain, or enable/disable the service.`
const DeleteNFSService = `Delete (disable) NFS service on an SVM.`
const ModifyNFSService = `Update or delete NFS service on an SVM. Update can toggle NFSv3, NFSv4.0, NFSv4.1, and NFSv4.2, plus pNFS, NFS session trunking, NFS over RDMA, and the NFSv4 ID mapping domain.`

const CreateCIFSService = `Create (enable) CIFS/SMB service on an SVM by joining an Active Directory domain. Requires AD domain FQDN, admin credentials, and a CIFS server name (NetBIOS name).`
const UpdateCIFSService = `Update CIFS/SMB service on an SVM. Can rename the CIFS server.`
const DeleteCIFSService = `Delete (disable) CIFS/SMB service on an SVM. Unjoins the Active Directory domain.`
const ModifyCIFSService = `Update or delete CIFS/SMB service on an SVM.`

const CreateDNS = `Configure DNS on an SVM. Required before joining Active Directory or resolving hostnames.`
const DeleteDNS = `Remove DNS configuration from an SVM.`

const CreateQtree = `Create Qtree on a cluster by cluster name.`
const UpdateQtree = `Update Qtree name on a cluster by cluster name.`
const DeleteQtree = `Delete Qtree on a cluster by cluster name.`
const ModifyQtree = `Update or delete Qtree on a cluster by cluster name.`

const CreateNVMeService = `Create NVMe service on a cluster by cluster name.`
const UpdateNVMeService = `Update NVMe service admin state on a cluster by cluster name.`
const DeleteNVMeService = `Delete NVMe service on a cluster by cluster name.`
const ModifyNVMeService = `Update or delete NVMe service on a cluster by cluster name.`

const CreateIscsiService = `Create iSCSI service on a cluster by cluster name.`
const UpdateIscsiService = `Update iSCSI service admin state on a cluster by cluster name.`
const DeleteIscsiService = `Delete iSCSI service on a cluster by cluster name.`
const ModifyIscsiService = `Update or delete iSCSI service on a cluster by cluster name.`

const CreateNetworkIPInterface = `Create Network IP interface on a cluster by cluster name.`
const UpdateNetworkIPInterface = `Update Network IP interface with auto revert enable/disable and service policy name on a cluster by cluster name.`
const DeleteNetworkIPInterface = `Delete Network IP interface on a cluster by cluster name.`
const ModifyNetworkIPInterface = `Update or delete Network IP interface on a cluster by cluster name.`

const CreateNVMeSubsystem = `Create NVMe subsystem on a cluster by cluster name.`
const UpdateNVMeSubsystem = `Update NVMe subsystem comment on a cluster by cluster name.`
const DeleteNVMeSubsystem = `Delete NVMe subsystem on a cluster by cluster name.`
const ModifyNVMeSubsystem = `Update or delete NVMe subsystem on a cluster by cluster name.`

const AddNVMeSubsystemHost = `Add a host NQN to an NVMe subsystem on a cluster by cluster name.`
const RemoveNVMeSubsystemHost = `Remove a host NQN from an NVMe subsystem on a cluster by cluster name.`

const CreateNVMeNamespace = `Create NVMe namespace on a cluster by cluster name.`
const UpdateNVMeNamespace = `Update NVMe namespace total provisioned size on a cluster by cluster name.`
const DeleteNVMeNamespace = `Delete NVMe namespace on a cluster by cluster name.`
const ModifyNVMeNamespace = `Update or delete NVMe namespace on a cluster by cluster name.`

const CreateNVMeSubsystemMap = `Create NVMe subsystem map on a cluster by cluster name.`
const DeleteNVMeSubsystemMap = `Delete NVMe subsystem map on a cluster by cluster name.`

const CreateLUN = `Create a LUN on a specified volume and SVM with a given size and OS type. This tool can be used when creating storage-unit on ASAr2 platform.`
const UpdateLUN = `Update a LUN: resize, rename, or toggle enable/disable state (online/offline). This tool can be used when updating storage-unit on ASAr2 platform.`
const DeleteLUN = `Delete a LUN from a specified volume and SVM. This tool can be used when deleting storage-unit on ASAr2 platform.`
const ModifyLUN = `Update or delete a LUN from a specified volume and SVM. This tool can be used when updating or deleting storage-unit on ASAr2 platform.`

const CreateFCPService = `Create FCP service on a cluster by cluster name.`
const UpdateFCPService = `Update FCP service admin state on a cluster by cluster name.`
const DeleteFCPService = `Delete FCP service on a cluster by cluster name.`
const ModifyFCPService = `Update or delete FCP service on a cluster by cluster name.`

const CreateFCInterface = `Create FC interface on a cluster by cluster name.`
const UpdateFCInterface = `Update FC interface admin state, name of the FC port and node on which the FC port is located on a cluster by cluster name.`
const DeleteFCInterface = `Delete FC interface on a cluster by cluster name.`
const ModifyFCInterface = `Update or delete FC interface on a cluster by cluster name.`

const CreateIGroup = `Create an igroup (initiator group) on a cluster by cluster name.`
const UpdateIGroup = `Update an igroup name, comment, host operating system on a cluster by cluster name.`
const DeleteIGroup = `Delete an igroup on a cluster by cluster name.`
const ModifyIGroup = `Update or delete an igroup on a cluster by cluster name.`
const AddIGroupInitiator = `Add an initiator to an igroup on a cluster by cluster name.`
const RemoveIGroupInitiator = `Remove an initiator from an igroup on a cluster by cluster name.`

const CreateLunMap = `Create a LUN map on a cluster by cluster name. Maps a LUN to an igroup, making the LUN accessible to the initiators in the igroup.`
const DeleteLunMap = `Delete a LUN map on a cluster by cluster name. Removes the mapping between a LUN and an igroup.`

const CreateSnapMirror = `Create a SnapMirror relationship on the destination cluster, named by destination_cluster_name (cluster_name is accepted as a deprecated alias). source.path and destination.path use <svm>:<volume>, <svm>: for SVM DR, <svm>:/cg/<name> for a consistency group, or <svm>:/bucket/<name> for an S3 bucket; both must be the same kind. Volume existence, state, type and size checks apply only to volume endpoints. Set source_cluster_name to a registered cluster name when the source is on a different cluster; omit it for a same-cluster source, or when the source cluster is not registered but the source SVM is peered with the destination SVM, in which case only destination-side checks run and ONTAP validates the source. Before creating across clusters or SVMs, call validate_replication with both endpoint paths and policy_name, and proceed only if can_replicate is true. The preflight verifies SVM and volume existence, volume readiness/types, policy, conflicting relationships, and—across clusters—intercluster LIFs, reciprocal cluster peering, and ONTAP version compatibility. SVM peering with the snapmirror application is required, and checked, whenever the source and destination SVMs differ or are on different clusters; for an unregistered source cluster only the destination side of the SVM peer is checked. This tool repeats the read-only preflight immediately before the create request and refuses to create on failed or unverifiable checks. A matching existing relationship is reused without another create request; the result reports its state and, if it is uninitialized, broken off or paused, the operation that makes it replicate.`
const UpdateSnapMirror = `Update a SnapMirror relationship on a cluster by cluster name. Supports updating the snapmirror policy, snapmirror relationship state and transfer schedule of an existing relationship identified by its destination SVM and volume.`
const DeleteSnapMirror = `Delete a SnapMirror relationship on a cluster by cluster name. Identifies the relationship by destination SVM and volume names.`
const ModifySnapMirror = `Update or delete a SnapMirror relationship on a cluster by cluster name. Identifies the relationship by destination SVM and volume names. initialize, break, resync, quiesce (or pause) and resume operations are supported for update.`
const InitializeSnapMirror = `Initialize a SnapMirror relationship on a cluster by cluster name. Starts the baseline transfer from source to destination. Identifies the relationship by destination SVM and volume names.`
const UpdateSnapMirrorTransfer = `Trigger a SnapMirror transfer initialize or update on a cluster by cluster name. Transfers new data from source to destination to bring the relationship up to date. Identifies the relationship by destination SVM and volume names.`
const AbortSnapMirrorTransfer = `Abort a SnapMirror transfer on a cluster by cluster name. Identifies the relationship by destination SVM and volume names. This tool would abort active snapmirror transfer only.`
const BreakSnapMirror = `Break a SnapMirror relationship on a cluster by cluster name. Sets the relationship state to broken_off, making the destination volume read-write. Identifies the relationship by destination SVM and volume names.`
const ResyncSnapMirror = `Resync a SnapMirror relationship on a cluster by cluster name. Re-establishes replication by setting the state back to snapmirrored. Identifies the relationship by destination SVM and volume names.`

const ListOntapEndpoints = `List ONTAP REST collection endpoints in the catalog.
The catalog contains all endpoints — can be large. Prefer search_ontap_endpoints for targeted discovery.
Use the optional 'match' parameter to filter by substring or keyword (e.g. "snapshot", "lun", "export").
Omit 'match' only when you want a full overview of all available endpoints.`

const SearchOntapEndpoints = `Search the catalog by keyword across endpoint paths, summaries, and tags (e.g. "snapshot", "lun", "nfs").`

const DescribeOntapEndpoint = `List the fields, filters and path parameters of an endpoint. Call before ontap_get to learn valid filter names and which sub-objects need explicit fields (e.g. "space.*", "efficiency.*").
Pass cluster_name to automatically filter out fields and filters not available in that cluster's ONTAP version.`

const CreateSVM = `Create an SVM on a cluster by cluster name.`
const UpdateSVM = `Update an SVM name, comment, or SVM state on a cluster by cluster name.`
const DeleteSVM = `Delete an SVM on a cluster by cluster name.`
const ModifySVM = `Update or delete an SVM on a cluster by cluster name.`
const CreateSVMPeer = `Create an SVM peer relationship between source and destination SVMs, then accept it on the destination. The application defaults to snapmirror. Set accept_only to accept a proposal created out of band without creating one.`
const DeleteSVMPeer = `Delete the exact SVM peer relationship identified by source cluster and SVM plus destination cluster and SVM. The relationship is removed across both clusters.`

const CreateClusterPeer = `Create a cluster peer relationship on source and destination registered cluster identifiers.`
const DeleteClusterPeer = `Delete a cluster peer relationship on source and destination registered cluster identifiers.`

const OntapGet = `Execute a read-only GET against any ONTAP REST endpoint.
Don't know the path? Call search_ontap_endpoints first.
Unsure which fields exist? Call once with fields=* and max_records=1 to see one full record, then request only the fields you need for the full list.

RULES:
1. Always specify 'fields' using dot-notation for nested values. Omitting it returns only key fields (usually name and uuid) for collections.
   BAD:  {"cluster_name":"dc1","path":"/storage/volumes"}
   GOOD: {"cluster_name":"dc1","path":"/storage/volumes","fields":"name,state,svm.name,space.size"}
2. Looking for specific items? Use 'filters' instead of fetching everything and searching the result.
   WRONG: {"cluster_name":"dc1","path":"/storage/volumes","fields":"name,uuid"}  ← fetches everything to find one volume
   RIGHT: {"cluster_name":"dc1","path":"/storage/volumes","fields":"uuid","filters":{"name":"<vol>","svm.name":"<svm>"}}
   When the user asks to list all items, omit filters and request only the fields you need.
3. To query a sub-resource with a UUID path (e.g. /storage/volumes/{volume.uuid}/snapshots):
   a. {"cluster_name":"dc1","path":"/storage/volumes","fields":"uuid","filters":{"name":"<vol>","svm.name":"<svm>"}}
   b. {"cluster_name":"dc1","path":"/storage/volumes/{volume.uuid}/snapshots","path_params":{"volume.uuid":"<uuid-from-a>"},"fields":"name,create_time"}

Parameters:
- fields:      comma-separated fields, e.g. "name,svm.name,space.size" — use "space.*" to expand sub-objects
- filters:     key-value object using ONTAP query syntax:
               exact "svm.name":"vs1", wildcard "name":"vol*", OR "state":"online|offline",
               NOT "state":"!offline", greater/less "space.size":">1073741824"
- path_params: values for {param} placeholders in templated paths, e.g. {"volume.uuid":"abc-123"}
- max_records: cap result count; omit to return all

Example — list all items (no filters):
{"cluster_name":"dc1","path":"/storage/volumes","fields":"name,svm.name,state,space.size,space.used"}

Example — collection with filter:
{"cluster_name":"dc1","path":"/storage/volumes","fields":"name,uuid,svm.name,state","filters":{"svm.name":"vs1"}}

Example — snapshots for a volume (2 calls):
Call 1: {"cluster_name":"dc1","path":"/storage/volumes","fields":"uuid","filters":{"name":"vol1","svm.name":"vs1"}}
Call 2: {"cluster_name":"dc1","path":"/storage/volumes/{volume.uuid}/snapshots","path_params":{"volume.uuid":"<uuid-from-call-1>"},"fields":"name,create_time,comment"}`
