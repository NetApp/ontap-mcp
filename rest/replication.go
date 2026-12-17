package rest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

type InterclusterLIF struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	State   string `json:"state"`
	IP      struct {
		Address string `json:"address"`
	} `json:"ip"`
	Location struct {
		HomeNode struct {
			Name string `json:"name"`
		} `json:"home_node"`
	} `json:"location"`
}

type ClusterPeer struct {
	Name   string `json:"name"`
	UUID   string `json:"uuid"`
	Status struct {
		State   string `json:"state"`
		Message string `json:"message"`
	} `json:"status"`
}

type SVMPeer struct {
	UUID         string   `json:"uuid"`
	State        string   `json:"state"`
	Applications []string `json:"applications"`
	SVM          struct {
		Name string `json:"name"`
	} `json:"svm"`
	Peer struct {
		Cluster struct {
			Name string `json:"name"`
		} `json:"cluster"`
		SVM struct {
			Name string `json:"name"`
		} `json:"svm"`
	} `json:"peer"`
}

type ReplicationVolume struct {
	UUID     string `json:"uuid"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	State    string `json:"state"`
	Size     int64  `json:"size"`
	Autosize struct {
		Mode string `json:"mode"`
	} `json:"autosize"`
	SVM struct {
		Name string `json:"name"`
	} `json:"svm"`
}

func (c *Client) FindReplicationSVM(ctx context.Context, name string) (bool, error) {
	params := url.Values{}
	params.Set("name", name)
	params.Set("fields", "name")
	raw, err := c.GenericGet(ctx, "/svm/svms", params, 2)
	if err != nil {
		return false, err
	}
	var result struct {
		Records []struct {
			Name string `json:"name"`
		} `json:"records"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return false, err
	}
	switch len(result.Records) {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, fmt.Errorf("found %d SVMs named %q, expected at most 1", len(result.Records), name)
	}
}

type ReplicationPolicy struct {
	Name string `json:"name"`
	// Type is async, sync or continuous.
	Type string `json:"type"`
	// SyncType is set for sync policies: sync, strict_sync, automated_failover or automated_failover_duplex.
	SyncType string `json:"sync_type"`
	// Scope is cluster for policies every SVM can use, or svm for a policy owned by one SVM.
	Scope string `json:"scope"`
	SVM   struct {
		Name string `json:"name"`
	} `json:"svm"`
}

type ReplicationRelationship struct {
	UUID            string `json:"uuid"`
	State           string `json:"state"`
	Healthy         *bool  `json:"healthy"`
	UnhealthyReason []struct {
		Message string `json:"message"`
	} `json:"unhealthy_reason"`
	Source struct {
		Path    string `json:"path"`
		Cluster struct {
			Name string `json:"name"`
		} `json:"cluster"`
	} `json:"source"`
	Destination struct {
		Path string `json:"path"`
	} `json:"destination"`
	Policy struct {
		Name string `json:"name"`
	} `json:"policy"`
}

func (c *Client) GetInterclusterLIFs(ctx context.Context) ([]InterclusterLIF, error) {
	params := url.Values{}
	params.Set("services", "intercluster_core")
	params.Set("fields", "name,enabled,state,ip.address,location.home_node.name")

	var result struct {
		Records []InterclusterLIF `json:"records"`
	}
	raw, err := c.GenericGet(ctx, "/network/ip/interfaces", params, 0)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return result.Records, nil
}

func (c *Client) FindReplicationVolume(ctx context.Context, svm, volume string) (ReplicationVolume, bool, error) {
	params := url.Values{}
	params.Set("name", volume)
	params.Set("svm.name", svm)
	params.Set("fields", "uuid,name,svm.name,type,state,size,autosize.mode")
	raw, err := c.GenericGet(ctx, "/storage/volumes", params, 2)
	if err != nil {
		return ReplicationVolume{}, false, err
	}
	var result struct {
		Records []ReplicationVolume `json:"records"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return ReplicationVolume{}, false, err
	}
	switch len(result.Records) {
	case 0:
		return ReplicationVolume{}, false, nil
	case 1:
		return result.Records[0], true, nil
	default:
		return ReplicationVolume{}, false, fmt.Errorf("found %d volumes named %q on SVM %q, expected at most 1", len(result.Records), volume, svm)
	}
}

func (c *Client) FindReplicationPolicy(ctx context.Context, name, svm string) (ReplicationPolicy, bool, error) {
	params := url.Values{}
	params.Set("name", name)
	params.Set("fields", "name,type,sync_type,scope,svm.name")
	raw, err := c.GenericGet(ctx, "/snapmirror/policies", params, 0)
	if err != nil {
		return ReplicationPolicy{}, false, err
	}
	var result struct {
		Records []ReplicationPolicy `json:"records"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return ReplicationPolicy{}, false, err
	}
	policy, found := selectReplicationPolicy(result.Records, svm)
	return policy, found, nil
}

func selectReplicationPolicy(policies []ReplicationPolicy, svm string) (ReplicationPolicy, bool) {
	if svm != "" {
		for _, p := range policies {
			if strings.EqualFold(p.Scope, "svm") && strings.EqualFold(p.SVM.Name, svm) {
				return p, true
			}
		}
	}
	for _, p := range policies {
		if strings.EqualFold(p.Scope, "cluster") {
			return p, true
		}
	}
	return ReplicationPolicy{}, false
}

func (c *Client) FindReplicationRelationship(ctx context.Context, destinationPath string) (ReplicationRelationship, bool, error) {
	params := url.Values{}
	params.Set("destination.path", destinationPath)
	params.Set("fields", "uuid,state,healthy,unhealthy_reason,source.path,source.cluster.name,destination.path,policy.name")
	raw, err := c.GenericGet(ctx, "/snapmirror/relationships", params, 2)
	if err != nil {
		return ReplicationRelationship{}, false, err
	}
	var result struct {
		Records []ReplicationRelationship `json:"records"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return ReplicationRelationship{}, false, err
	}
	switch len(result.Records) {
	case 0:
		return ReplicationRelationship{}, false, nil
	case 1:
		return result.Records[0], true, nil
	default:
		return ReplicationRelationship{}, false, fmt.Errorf("found %d SnapMirror relationships with destination %q, expected at most 1", len(result.Records), destinationPath)
	}
}

func (c *Client) GetNodeCount(ctx context.Context) (int, error) {
	params := url.Values{}

	var result struct {
		NumRecords int `json:"num_records"`
	}
	raw, err := c.GenericGet(ctx, "/cluster/nodes", params, 0)
	if err != nil {
		return 0, err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return 0, err
	}
	return result.NumRecords, nil
}

func (c *Client) GetClusterPeers(ctx context.Context, peerCluster string) ([]ClusterPeer, error) {
	params := url.Values{}
	params.Set("remote.name", peerCluster)
	params.Set("fields", "name,uuid,status")

	var result struct {
		Records []ClusterPeer `json:"records"`
	}
	raw, err := c.GenericGet(ctx, "/cluster/peers", params, 0)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return result.Records, nil
}

// GetClusterPeerRemoteName returns the remote cluster's own name for the local cluster peer
// named peerName, or "" when there is no single such peer.
func (c *Client) GetClusterPeerRemoteName(ctx context.Context, peerName string) (string, error) {
	params := url.Values{}
	params.Set("name", peerName)
	params.Set("fields", "name,remote.name")
	raw, err := c.GenericGet(ctx, "/cluster/peers", params, 2)
	if err != nil {
		return "", err
	}
	var result struct {
		Records []struct {
			Remote struct {
				Name string `json:"name"`
			} `json:"remote"`
		} `json:"records"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	if len(result.Records) != 1 {
		return "", nil
	}
	return result.Records[0].Remote.Name, nil
}

func (c *Client) GetSVMPeers(ctx context.Context, localSVM, peerCluster, peerSVM string) ([]SVMPeer, error) {
	params := url.Values{}
	params.Set("svm.name", localSVM)
	if peerCluster != "" {
		params.Set("peer.cluster.name", peerCluster)
	}
	params.Set("peer.svm.name", peerSVM)
	params.Set("fields", "uuid,state,applications,svm.name,peer.cluster.name,peer.svm.name")

	var result struct {
		Records []SVMPeer `json:"records"`
	}
	raw, err := c.GenericGet(ctx, "/svm/peers", params, 0)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return result.Records, nil
}
