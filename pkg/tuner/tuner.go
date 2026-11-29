// Package tuner runs a full tuning analysis and returns a Report.
package tuner

import (
	"context"
	"fmt"
	"runtime"

	"github.com/koskenai/mytuner/internal/checks"
	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/internal/osinspect"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// Analyze connects to the server, runs the checks, and returns a Report.
func Analyze(ctx context.Context, o mytuner.Options) (*mytuner.Report, error) {
	for _, p := range o.Ignore {
		if err := mytuner.ValidateIDPattern(p); err != nil {
			return nil, err
		}
	}
	// Validate the check names before any connection, so a typo fails fast.
	all, err := checks.Default().Select(o.Only, o.Skip)
	if err != nil {
		return nil, err
	}
	conn, err := my.Connect(ctx, my.Options{DSN: o.DSN, Host: o.Host, Port: o.Port, Socket: o.Socket, User: o.User, DefaultsFile: o.DefaultsFile, StatementTimeout: o.StatementTimeout})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()

	var inspector osinspect.Inspector = osinspect.NoopInspector{}
	if o.OSInspect && runtime.GOOS == "linux" {
		inspector = osinspect.LocalInspector{}
	}
	probe, err := checks.Load(ctx, conn, conn.Version, checks.LoadOptions{
		OS: inspector, Local: conn.Local, ForceMem: float64(o.ForceMem), ForceSwap: float64(o.ForceSwap), SchemaLimit: o.SchemaLimit,
	})
	if err != nil {
		return nil, err
	}
	probe.Now = o.Now
	probe.Verbose = o.Verbose
	if probe.SN("Questions") < 1 {
		return nil, fmt.Errorf("the server has not answered any queries yet, so there is nothing to analyze")
	}

	advice := all.RunAll(ctx, probe)
	advice = checks.AdaptToEnvironment(advice, probe.Var, probe.Flavor)
	advice, ignored := mytuner.FilterIgnored(advice, o.Ignore)

	rep := mytuner.NewReport(conn.Version.String(), advice)
	rep.Topology = &probe.Topology
	rep.Flavor = &probe.Flavor
	rep.Ignored = ignored
	rep.Score, rep.Health = healthScore(probe, advice)
	rep.GradeLetter = gradeFor(rep.Score)
	return rep, nil
}
