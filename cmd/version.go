package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

// version is set at build time via:
//
//	go build -ldflags "-X github.com/dominionthedev/mushmellow/cmd.version=v1.0.0"
//
// Left as "dev" for a plain `go build` or `go run`, so a local build
// never silently claims to be a real release.
var version = "dev"

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "print the mushmellow version",
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Println(version)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)
	rootCmd.Flags().Bool("version", false, "print the mushmellow version")
}
