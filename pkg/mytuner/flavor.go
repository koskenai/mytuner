package mytuner

// Flavor says which MySQL distribution or service answers the connection.
type Flavor struct {
	// Name is mysql, mariadb, percona, aurora, rds, azure, cloudsql, tidb or galera-cluster.
	Name string `json:"name"`
	// Managed is true for a hosted service that restricts server settings.
	Managed bool `json:"managed"`
	// Packaging is version_comment, such as "MySQL Community Server - GPL".
	Packaging string `json:"packaging,omitempty"`
	// Evidence lists the signals behind Name.
	Evidence []string `json:"evidence,omitempty"`
}
