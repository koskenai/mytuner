package checks

// Ported from mysql_plugins of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// PluginsCheck lists the active plugins, other than INFORMATION_SCHEMA tables.
type PluginsCheck struct{}

func init() { register(PluginsCheck{}) }

func (PluginsCheck) Name() string { return "plugins" }

func (PluginsCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const s = "Plugins"
	rows, err := p.Lines(ctx, "SELECT PLUGIN_NAME, PLUGIN_VERSION, PLUGIN_STATUS, PLUGIN_TYPE FROM information_schema.PLUGINS WHERE PLUGIN_STATUS = 'ACTIVE' AND PLUGIN_TYPE != 'INFORMATION SCHEMA' ORDER BY PLUGIN_TYPE, PLUGIN_NAME")
	if err != nil {
		return []mytuner.Advice{queryFailed("plugins.query-failed", s, "the active plugins", err)}
	}
	if len(rows) == 0 {
		return []mytuner.Advice{{ID: "plugins.none-active", Level: mytuner.Info, Section: s, Title: "No active plugins",
			Message: "information_schema.PLUGINS lists no active plugin besides the INFORMATION_SCHEMA tables."}}
	}
	types := map[string]int{}
	var order []string
	items := make([]string, 0, len(rows))
	for _, l := range rows {
		f := strings.Split(l, "\t")
		for len(f) < 4 {
			f = append(f, "")
		}
		if types[f[3]] == 0 {
			order = append(order, f[3])
		}
		types[f[3]]++
		items = append(items, fmt.Sprintf("%s %s (%s)", f[0], f[1], strings.ToLower(f[3])))
	}
	counts := make([]string, 0, len(order))
	for _, t := range order {
		counts = append(counts, fmt.Sprintf("%d %s", types[t], strings.ToLower(t)))
	}
	return []mytuner.Advice{{ID: "plugins.active", Level: mytuner.Info, Section: s, Title: "Active plugins",
		Message: fmt.Sprintf("%d plugins are active: %s.", len(rows), strings.Join(counts, ", ")),
		Detail:  securityList(items)}}
}
