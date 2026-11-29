package mytuner

// Sizes gives the size of the user databases of the server, in bytes. The values come from
// information_schema.TABLES, so they are the estimates of the storage engines.
type Sizes struct {
	// Total is the data and the indexes of all the user databases.
	Total     uint64      `json:"total"`
	Databases []DBSize    `json:"databases"`
	Largest   []TableSize `json:"largest,omitempty"`
}

// DBSize is the size of one database.
type DBSize struct {
	Name   string `json:"name"`
	Data   uint64 `json:"data"`
	Index  uint64 `json:"index"`
	Total  uint64 `json:"total"`
	Tables int    `json:"tables"`
	Rows   uint64 `json:"rows"`
}

// TableSize is the size of one table.
type TableSize struct {
	Database string `json:"database"`
	Name     string `json:"name"`
	Data     uint64 `json:"data"`
	Index    uint64 `json:"index"`
	Total    uint64 `json:"total"`
	Rows     uint64 `json:"rows"`
}
