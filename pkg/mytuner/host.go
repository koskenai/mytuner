package mytuner

// Host describes the server process on this host and the memory that it can use. mytuner
// fills it when it finds the server process: from the peer of a Unix socket, or from
// -container. The memory sizing advice uses Budget.
type Host struct {
	// PID is the server process in the process namespace of mytuner.
	PID int `json:"pid"`
	// Container, Image and Ports come from the Docker API when -container names the server.
	Container string   `json:"container,omitempty"`
	Image     string   `json:"image,omitempty"`
	Ports     []string `json:"ports,omitempty"`
	// Cgroup is the cgroup path of the server process.
	Cgroup string `json:"cgroup,omitempty"`
	// MemTotal is the RAM of the host. MemLimit is the lowest memory limit of the cgroup of
	// the server and of its parents, 0 when there is no limit.
	MemTotal uint64 `json:"mem_total"`
	MemLimit uint64 `json:"mem_limit,omitempty"`
	// CPULimit is the CPU quota of the cgroup in CPUs, 0 when there is no quota.
	CPULimit float64 `json:"cpu_limit,omitempty"`
	// OtherRSS is the resident memory of the processes outside the cgroup of the server.
	OtherRSS uint64 `json:"other_rss"`
	// Dedicated is true when the other processes use at most 15% of the RAM.
	Dedicated bool `json:"dedicated"`
	// Budget is the memory for the server: MemLimit or MemTotal, minus OtherRSS on a shared host.
	Budget uint64 `json:"budget"`
	// Others are the largest memory users outside the server, by cgroup.
	Others []Consumer `json:"others,omitempty"`
}

// Consumer is one group of processes outside the server and its resident memory.
type Consumer struct {
	Name string `json:"name"`
	RSS  uint64 `json:"rss"`
}
