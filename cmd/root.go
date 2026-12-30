package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "mushmellow",
	Short: "mushmellow - a deterministic orchestration runtime for dev workflows",
	// SilenceUsage: cobra dumps the full usage block under every
	// returned error uniformly - arg-count mistakes and runtime
	// failures (workspace not found, a puff failed) alike. A runtime
	// error has nothing to do with usage, and the noise is worse for
	// anything scripting against this, so it's off everywhere. An arg
	// mistake still gets a clear one-line message plus --help is
	// always available; it just doesn't get the usage block dumped
	// automatically.
	SilenceUsage: true,
	// SilenceErrors: cobra's default also auto-prints "Error: <msg>"
	// itself on top of whatever Execute() does with the returned
	// error - two different error lines for one failure. Execute()
	// below is the single place that prints an error.
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if v, _ := cmd.Flags().GetBool("version"); v {
			fmt.Println(version)
			return nil
		}
		return cmd.Help()
	},
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "mushmellow: %v\n", err)
		os.Exit(1)
	}
}
