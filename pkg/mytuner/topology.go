package mytuner

// Topology describes where the analyzed server sits in a replication group,
// as seen from that server alone. Every field is best-effort: a field is empty
// when the connected user lacks the privilege to read it.
type Topology struct {
	// Role is one of source, replica, source_replica (a replica with its own
	// replicas), galera_node, group_member, standalone or unknown.
	Role string `json:"role"`
	// ServerID is server_id. ServerUUID is server_uuid (MySQL only).
	ServerID   string `json:"server_id,omitempty"`
	ServerUUID string `json:"server_uuid,omitempty"`
	// GTIDMode is gtid_mode on MySQL, or ON when MariaDB has a gtid_current_pos.
	GTIDMode string `json:"gtid_mode,omitempty"`
	// ReadOnly is true when read_only or super_read_only is ON.
	ReadOnly bool `json:"read_only,omitempty"`
	// Upstream is the source this server replicates from. Set on replicas only.
	Upstream *Node `json:"upstream,omitempty"`
	// Downstream lists the replicas registered with this server.
	Downstream []Node `json:"downstream,omitempty"`
	// Cluster is set for a Galera cluster or a Group Replication group.
	Cluster *Cluster `json:"cluster,omitempty"`
}

// Node is one end of a replication connection.
type Node struct {
	Host       string `json:"host,omitempty"`
	Port       int    `json:"port,omitempty"`
	ServerID   string `json:"server_id,omitempty"`
	IORunning  string `json:"io_running,omitempty"`  // upstream only: Yes, No or Connecting
	SQLRunning string `json:"sql_running,omitempty"` // upstream only
	// LagSeconds is Seconds_Behind_Source. Nil when the server reports NULL.
	LagSeconds *int64 `json:"lag_seconds,omitempty"`
}

// Cluster describes a Galera cluster or a Group Replication group.
type Cluster struct {
	Kind    string   `json:"kind"` // galera or group_replication
	Name    string   `json:"name,omitempty"`
	Size    int      `json:"size,omitempty"`
	State   string   `json:"state,omitempty"` // wsrep_local_state_comment or MEMBER_STATE
	Members []string `json:"members,omitempty"`
}
