# Tools

The following tools are provided by the ONTAP MCP server.

ONTAP MCP provides a set of tools that can be used to interact with the ONTAP API. These tools are designed to help users discover and manage their ONTAP clusters more efficiently. The tools are categorized based on their functionality, such as API discovery, volume management, data protection, CIFS/SMB integration, NFS export policy management, performance management, SVM management, qtree management, network interface management, LUN and igroup management, iSCSI management, FCP management, NVMe management, and multi-cluster management.

All ONTAP MCP tools are annotated with hint metadata: `readOnlyHint`, `idempotentHint`, and `destructiveHint`. The `readOnlyHint` indicates that the tool does not modify any data and is safe to use for discovery and information retrieval. The `destructiveHint` indicates that the tool performs actions that can modify or delete data, and should be used with caution.

If you want to run the ONTAP MCP server in read-only mode, you can start the server with the `--read-only` flag. In this mode, only tools with the `readOnlyHint` will be available for use, ensuring that no modifications can be made to the ONTAP cluster.

We recommend starting the server with the `--stateless` flag. It keeps no per-client MCP sessions, which also makes it work behind proxies that strip session headers. See the [configuration documentation](install.md#configuration) for more details.

To respond with `application/json` instead of `text/event-stream` (e.g. behind gateways that do not relay SSE/chunked responses), use the `--json-response` flag. See the [configuration documentation](install.md#configuration) for more details.

## API Discovery

- `list_ontap_endpoints` (available when the API catalog is loaded)
- `search_ontap_endpoints` (available when the API catalog is loaded)
- `describe_ontap_endpoint` (available when the API catalog is loaded)
- `ontap_get`

## Volume Management

- `create_volume` — FlexVol by default (`aggregate_name` on CDOT; omit on AFX). FlexGroup on Unified NAS (AFF/FAS) when `style=flexgroup` with `aggregate_names` (optional `constituents_per_aggregate`, `optimize_aggr_list`, `granular_data`). Not used to provision ASA r2 (storage units); FlexGroup is not supported on classic ASA.
- `update_volume`
- `delete_volume`

## Data Protection

- `create_snapshot`
- `delete_snapshot`
- `restore_snapshot`
- `create_snapshot_policy`
- `update_snapshot_policy`
- `delete_snapshot_policy`
- `create_schedule`
- `add_schedule_in_snapshot_policy`
- `update_schedule_in_snapshot_policy`
- `remove_schedule_in_snapshot_policy`

## CIFS/SMB Integration

- `create_cifs_share`
- `update_cifs_share`
- `delete_cifs_share`

## CIFS Service Management

- `create_cifs_service`
- `update_cifs_service`
- `delete_cifs_service`

## NFS Service Management

- `create_nfs_service` — optional `v41_pnfs_enabled`, `v41_trunking_enabled`, `rdma_enabled`, `v42_enabled`, and `v4_id_domain`, along with the NFSv3, NFSv4.0, and NFSv4.1 toggles. The same fields are accepted by `update_nfs_service` and `modify_nfs_service`. Omitted fields are not sent. ONTAP enables RDMA on create when `rdma_enabled` is omitted, and ONTAP 9.19 enables NFSv4.2 on create when `v42_enabled` is omitted. Older clusters may reject `v42_enabled`. pNFS and session trunking cannot be turned on in a request that sets `v41_enabled` to false.
- `update_nfs_service`
- `delete_nfs_service`

## NFS Export Policy Management

- `create_nfs_export_policies`
- `update_nfs_export_policies`
- `delete_nfs_export_policies`
- `create_nfs_export_policies_rules`
- `update_nfs_export_policies_rules`
- `delete_nfs_export_policies_rules`

## Performance Management

- `list_qos_policies`
- `create_qos_policy`
- `update_qos_policy`
- `delete_qos_policy`


## Snapmirror Management
- `validate_replication`
- `create_snapmirror`
- `update_snapmirror_transfer`
- `abort_snapmirror_transfer` (available in `multiplex` or `both` mode)
- `modify_snapmirror` (available in `multiplex` or `both` mode)
- `update_snapmirror`
- `delete_snapmirror`
- `initialize_snapmirror`
- `break_snapmirror`
- `resync_snapmirror`

The `update_snapmirror`, `delete_snapmirror`, `initialize_snapmirror`, `break_snapmirror`, and `resync_snapmirror` tools are available in `legacy` or `both` mode. In the default `multiplex` mode, use `modify_snapmirror` for these relationship operations. The `abort_snapmirror_transfer` tool only aborts an active transfer.

### Replication preflight and creation

!!! warning "Breaking change: `create_snapmirror` parameters"
    `create_snapmirror` no longer accepts `cluster_name`. Name the destination cluster with `destination_cluster_name`, and set `source_cluster_name` when the source is on a different registered cluster. Calls that still send `cluster_name` fail schema validation. The other SnapMirror tools (`modify_snapmirror` and the legacy update, delete, initialize, break and resync tools) still use `cluster_name` for the destination cluster.

For replication across clusters or SVMs, call `validate_replication` first with both endpoint paths and the destination policy. Set `source_cluster_name` to the registered source cluster, or leave it out when the source is on the destination cluster or its cluster is not known or not registered; the source is then looked up the same way `create_snapmirror` does it, as described below. Continue to `create_snapmirror` only when `can_replicate` is `true`. If it is `false`, report the blocker(s) from `missing_prerequisites` and do not call `create_snapmirror`. A failed or unverifiable prerequisite blocks creation. The create tool repeats these read-only checks immediately before creating the relationship.

The response includes an overall `message`, `can_replicate`, a `checks` array, and `missing_prerequisites`. Each check reports its `name`, `scope`, `passed`, `verifiable`, and explanatory `message`. Treat a failed check or a check with `verifiable: false` as a blocker; use `missing_prerequisites` to explain why validation did not pass. Cross-cluster checks also include source and destination ONTAP versions when available.

The preflight verifies:

- The named source and destination SVMs exist. Endpoint paths are provided as `source.path` and `destination.path`, and both must be the same kind:
  - `<svm>:<volume>` for a volume
  - `<svm>:` for SVM DR
  - `<svm>:/cg/<name>` for a consistency group
  - `<svm>:/bucket/<name>` for an S3 bucket
- For SVM DR, consistency group and S3 bucket endpoints, the volume checks below are skipped and an `endpoint_type` check says so; ONTAP validates those endpoints when the relationship is created.
- When volume paths are supplied, both volumes exist and are online. The source volume must have type `rw` or `dp`; the destination must have type `dp` (or `rw` when its matching relationship is `broken_off`, since breaking a relationship makes the destination writable until resync) and must be at least as large as the source, unless its autosize mode is `grow` or `grow_shrink`, which lets it grow during transfers.
- When `policy_name` is supplied, the policy exists on the destination, owned by the destination SVM or at cluster scope (a policy owned by another SVM is not used), and has type `async`, `sync` (Sync, StrictSync and SnapMirror active sync policies) or `continuous`.
- The destination does not have a conflicting SnapMirror relationship. A matching existing relationship can be reused by `create_snapmirror`, which reports its state and, when it is `uninitialized`, `broken_off` or `paused`, the initialize, resync or resume operation that makes it replicate.
- For different clusters, both clusters have enabled/up intercluster LIFs, reciprocal cluster peering is available, and ONTAP versions are compatible for asynchronous XDP replication. The bundled matrix covers asynchronous XDP only: with a `sync` or `continuous` (S3) policy the `version_compatibility` check says the versions were not checked, and ONTAP validates them when the relationship is created. Set `source_cluster_name` in `create_snapmirror` to the registered source cluster identifier.
- When `validate_replication` or `create_snapmirror` is called without `source_cluster_name` and the source SVM is not on the destination cluster but is peered with the destination SVM, the source is on another cluster. The server matches that peer cluster against the registered clusters by ONTAP name, including the peer's remote name after a rename. If it is registered, the full cross-cluster checks run against it and a `source_cluster` check says which cluster was used. If it is not registered, only destination-side checks run, and a `source_cluster` check says which source checks were skipped.
- For different SVMs on the same cluster, reciprocal SVM peering with the `snapmirror` application is required.
- For different clusters, reciprocal SVM peering with the `snapmirror` application is also required. This applies to `validate_replication` when the SVM endpoints are supplied and to `create_snapmirror`.

The validator is read-only. It does not create missing SVMs, volumes, policies, LIFs, or peer relationships. Use `list_registered_clusters` for the identifiers configured in `ontap.yaml`.


## SVM Management

- `create_svm`
- `update_svm`
- `delete_svm`

## SVM Peer Management

- `create_svm_peer`
- `delete_svm_peer`

Both tools identify a relationship with four arguments:

| Argument | Description |
|----------|-------------|
| `source_cluster_name` | Registered cluster identifier containing the source SVM. |
| `source_svm_name` | Source or local SVM name. |
| `destination_cluster_name` | Registered cluster identifier containing the destination SVM. May equal the source cluster for intracluster peering. |
| `destination_svm_name` | Destination or remote SVM name. |

`create_svm_peer` creates the proposal on the source and accepts it on the destination as one operation. If the relationship already exists, its applications are added instead of creating a duplicate. The optional `applications` argument defaults to `snapmirror`.

Set `accept_only` to `true` when the proposal was created out of band. In this mode, the tool only finds and accepts the pending relationship on the destination; it never creates a proposal.

`delete_svm_peer` finds the exact relationship using both SVM names and the remote cluster, then removes all existing sides of the relationship. For an intracluster peer, it removes the relationship once on the shared cluster.

!!! note

	Cross-cluster SVM peering requires an existing cluster peer relationship. Both clusters must be registered with this ONTAP MCP server. These tools do not create cluster peers, intercluster LIFs, or SVM peer permissions.

## DNS Management

- `create_dns`
- `delete_dns`

## Qtree Management

- `create_qtree`
- `update_qtree`
- `delete_qtree`

## Network Interface Management

- `create_network_ip_interface`
- `update_network_ip_interface`
- `delete_network_ip_interface`

## LUN and igroup Management

- `create_lun`
- `update_lun`
- `delete_lun`
- `create_igroup`
- `update_igroup`
- `delete_igroup`
- `add_igroup_initiator`
- `remove_igroup_initiator`
- `create_lun_map`
- `delete_lun_map`

## iSCSI Management

- `create_iscsi_service`
- `update_iscsi_service`
- `delete_iscsi_service`

## FCP Management

- `create_fcp_service`
- `update_fcp_service`
- `delete_fcp_service`
- `create_fc_interface`
- `update_fc_interface`
- `delete_fc_interface`

## NVMe Management

- `create_nvme_service`
- `update_nvme_service`
- `delete_nvme_service`
- `create_nvme_subsystem`
- `update_nvme_subsystem`
- `delete_nvme_subsystem`
- `add_nvme_subsystem_host`
- `remove_nvme_subsystem_host`
- `create_nvme_namespace`
- `update_nvme_namespace`
- `delete_nvme_namespace`
- `create_nvme_subsystem_map`
- `delete_nvme_subsystem_map`

## Multi-Cluster Management

- `list_registered_clusters`
- `create_cluster_peer`
- `delete_cluster_peer`

### Cluster peer relationships

The cluster peer tools create or delete a peer relationship on both clusters in one operation. Both clusters must be registered in the same ONTAP MCP configuration and must have intercluster LIFs configured. Use the cluster identifiers from the `Pollers` section of `ontap.yaml`, not necessarily the cluster names reported by ONTAP. Call `list_registered_clusters` to discover the available identifiers.

| Argument | Description |
|----------|-------------|
| `source_cluster_name` | Registered identifier of the source cluster. |
| `destination_cluster_name` | Registered identifier of the destination cluster. |

`create_cluster_peer` discovers the intercluster LIF addresses on both clusters and generates the authentication passphrase internally. The caller does not provide LIF addresses or a passphrase.

`delete_cluster_peer` looks up the ONTAP cluster names and removes the matching relationship from both clusters. Deletion fails if either side has no matching relationship or has more than one matching relationship.

!!! warning

	`create_cluster_peer` and `delete_cluster_peer` modify both named clusters. `delete_cluster_peer` is destructive.

# Tool Mode

The ONTAP MCP server exposes mutating tools in two naming conventions, controlled by the `--tool-mode` flag (default: `multiplex`; env: `TOOL_MODE`): `legacy` and `both` are deprecated and will be removed in the next release, use `multiplex`

| Mode        | Description                                                                                                                |
|-------------|----------------------------------------------------------------------------------------------------------------------------|
| `legacy`    | Registers separate `update_*` and `delete_*` tools for each resource type.                                                 |
| `multiplex` | Registers a single `modify_*` tool per resource type that handles both update and delete in one call. This is the default. |
| `both`      | Registers both conventions simultaneously.                                                                                 |

Tool mode only controls whether the per-resource `update_*`/`delete_*` tools and/or the multiplexed `modify_*` tools are registered. All `create_*` tools are registered regardless of tool mode.

## Modify tools (available in `multiplex` or `both` mode)

- `modify_volume`
- `modify_snapshot_policy`
- `modify_schedule_in_snapshot_policy`
- `modify_qos_policy`
- `modify_nfs_export_policies`
- `modify_nfs_export_policies_rules`
- `modify_svm`
- `modify_cifs_share`
- `modify_nfs_service`
- `modify_cifs_service`
- `modify_qtree`
- `modify_nvme_service`
- `modify_iscsi_service`
- `modify_lun`
- `modify_network_ip_interface`
- `modify_nvme_subsystem`
- `modify_nvme_namespace`
- `modify_fcp_service`
- `modify_fc_interface`
- `modify_igroup`
- `modify_snapmirror`
- `modify_snapshot`