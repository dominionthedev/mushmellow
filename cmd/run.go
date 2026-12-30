package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/dominionthedev/mushmellow/internal/graph"
	"github.com/dominionthedev/mushmellow/internal/scheduler"
	"github.com/dominionthedev/mushmellow/internal/state"
	"github.com/dominionthedev/mushmellow/internal/workspace"
)

var runCmd = &cobra.Command{
	Use:   "run <puff>",
	Short: "run a puff and its dependency closure",
	Long: `run a puff and its dependency closure.

--branch KEY=VALUE (repeatable) runs the target puff once with those
field overrides layered onto its resolved profile env - the same
mechanism yaml-declared branch: matrices use, but ephemeral and
scoped to this one invocation: it is never written back into the
workspace file. Scope note: this branches the invoked puff itself; it
does not cascade to whatever might depend on it (see
graph.ExpandOnDemand's doc comment for why that's the right default).

--json prints the full Runtime State (internal/state.Run) as JSON on
stdout instead of the human table, and nothing else - no tail line,
no incidental prints - so it's safe to pipe into another tool. Exit
code still reflects the invoked puff's outcome either way (0 for
success/recovered, 1 otherwise), so --json doesn't change what a
script checking $? sees.

Interrupting the run (Ctrl-C, SIGTERM, or closing the terminal) stops
every running command, marks unfinished puffs cancelled, and still
saves and prints the result. Nothing new starts after that, cleanup
puffs and on_failure handlers included. Commands run without a
terminal, so they can't prompt for input such as a password.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		puffName := args[0]
		asJSON, err := cmd.Flags().GetBool("json")
		if err != nil {
			return err
		}

		overrides, err := cmd.Flags().GetStringToString("branch")
		if err != nil {
			return err
		}

		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		rootPath, err := workspace.FindWorkspaceRoot(cwd)
		if err != nil {
			return err
		}
		root, err := workspace.ParseFile(rootPath)
		if err != nil {
			return err
		}

		g, err := graph.Build(root)
		if err != nil {
			return fmt.Errorf("building graph: %w", err)
		}

		target := puffName
		if len(overrides) > 0 {
			target, err = g.ExpandOnDemand(puffName, overrides)
			if err != nil {
				return fmt.Errorf("--branch: %w", err)
			}
			if !asJSON {
				fmt.Printf("on-demand branch: %s -> %s (%v)\n", puffName, target, overrides)
			}
		}

		d := scheduler.New(root, g)
		if !asJSON {
			// Live step output only in human mode - --json's whole
			// point is that stdout carries exactly one parseable
			// object and nothing else.
			d.Output = os.Stdout
		}
		ctx, stop := cancelOnSignal()
		defer stop()
		result, runErr := d.RunContext(ctx, target)
		if result == nil {
			return runErr
		}

		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(result); err != nil {
				return fmt.Errorf("encoding result as json: %w", err)
			}
		} else {
			printReport(result)
		}

		if runErr != nil {
			return runErr
		}
		if final := result.Puffs[target]; final != nil &&
			final.Status != state.Success && final.Status != state.Recovered {
			os.Exit(1)
		}
		return nil
	},
}

// cancelOnSignal returns a context that ends when the process is asked
// to stop. Signals the parent set to be ignored (nohup, a shell's
// background job) stay ignored.
func cancelOnSignal() (context.Context, context.CancelFunc) {
	var sigs []os.Signal
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) {
			sigs = append(sigs, sig)
		}
	}
	if len(sigs) == 0 { // NotifyContext would take that as "all signals"
		return context.WithCancel(context.Background())
	}
	return signal.NotifyContext(context.Background(), sigs...)
}

func printReport(r *state.Run) {
	fmt.Printf("\nrun %s (invoked: %s)\n", r.RunID, r.InvokedPuff)
	fmt.Printf("%-28s %-10s %s\n", "PUFF", "STATUS", "NOTES")
	for name, ps := range r.Puffs {
		notes := ""
		switch ps.Status {
		case state.Blocked:
			notes = fmt.Sprintf("blocked by %s", ps.Reason)
		case state.Skipped:
			notes = fmt.Sprintf("skipped: %s", ps.Reason)
		case state.Cancelled:
			notes = ps.Reason
		}
		if ps.SelfHandler != nil && ps.SelfHandler.Fired {
			notes += fmt.Sprintf(" self_handler(recovered=%v)", ps.SelfHandler.Recovered)
		}
		if len(ps.Attempts) > 1 {
			notes += fmt.Sprintf(" attempts=%d", len(ps.Attempts))
		}
		fmt.Printf("%-28s %-10s %s\n", name, ps.Status, notes)
	}
	fmt.Printf("\nstate: .mushmellow/runs/%s/state.json\n", r.RunID)
}

func init() {
	runCmd.Flags().StringToString("branch", nil, "override a field for this run only, repeatable (KEY=VALUE)")
	runCmd.Flags().Bool("json", false, "print the full Runtime State as JSON instead of the human table")
	rootCmd.AddCommand(runCmd)
}
