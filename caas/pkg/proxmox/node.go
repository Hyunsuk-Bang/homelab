package proxmox

type NodeClient struct {
	nodeID string
	url    string
	*ProxmoxClient
}

func (pc *ProxmoxClient) Node(id string) *NodeClient {
	return &NodeClient{
		id,
		pc.url + "/nodes/" + id,
		pc,
	}
}
