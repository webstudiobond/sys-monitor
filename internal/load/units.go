package load

import (
	"context"
	"fmt"
	"strings"

	"github.com/webstudiobond/sys-monitor/internal/cmdexec"
)

const noPagerFlag = "--no-pager"

func failedUnits(ctx context.Context, runner cmdexec.Runner) ([]string, error) {
	output, err := runner.Output(ctx, &cmdexec.Spec{
		Name: cmdexec.BinSystemctl,
		Args: []string{"list-units", "--state=failed", "--no-legend", "--plain", noPagerFlag, "--full"},
	})
	if err != nil {
		return nil, fmt.Errorf("list failed units: %w", err)
	}
	return parseFailedUnits(output), nil
}

func parseFailedUnits(output []byte) []string {
	var units []string
	for line := range strings.SplitSeq(string(output), "\n") {
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "●"))
		if len(fields) == 0 {
			continue
		}
		if name := fields[0]; strings.Contains(name, ".") {
			units = append(units, name)
		}
	}
	return units
}
