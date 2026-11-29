package checks

import (
	"regexp"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

const hintManaged = " This is a hosted service. Change the settings in the parameter group or the server parameters of the provider. Do not use SET PERSIST or my.cnf."

var settingWord = regexp.MustCompile(`[a-z][a-z0-9_]{3,}`)

// mentionsSetting reports whether text names a server variable that exists on this server.
func mentionsSetting(text string, vars map[string]string) bool {
	for _, w := range settingWord.FindAllString(text, -1) {
		if _, ok := vars[w]; ok {
			return true
		}
	}
	return false
}

// AdaptToEnvironment adds one sentence to the Detail of advice that tells the reader to
// change a setting, when the server is a hosted service where my.cnf and SET PERSIST do not apply.
func AdaptToEnvironment(advice []mytuner.Advice, vars map[string]string, f mytuner.Flavor) []mytuner.Advice {
	if !f.Managed {
		return advice
	}
	for i := range advice {
		a := &advice[i]
		if a.Detail == "" || a.Level == mytuner.OK || a.Level == mytuner.Unknown {
			continue
		}
		if strings.HasSuffix(a.Detail, hintManaged) || !mentionsSetting(a.Detail, vars) {
			continue
		}
		a.Detail += hintManaged
	}
	return advice
}
