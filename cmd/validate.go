package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/spf13/cobra"

	"github.com/dominionthedev/mushmellow/internal/graph"
	"github.com/dominionthedev/mushmellow/internal/workspace"
)

// validateReport is validate's result as data, not just printf calls
// - the structure --json actually marshals, and what the human table
// is rendered from. One source of truth for both output modes
// instead of two independently-maintained code paths that could
// silently drift apart.
type validateReport struct {
	WorkspaceRoot string          `json:"workspace_root"`
	Members       []memberSummary `json:"members,omitempty"`
	OnFailure     string          `json:"on_failure"`
	BaseProfile   profileSummary  `json:"base_profile"`
	Nodes         []nodeSummary   `json:"nodes"`
}

type memberSummary struct {
	Path  string   `json:"path"`
	Puffs []string `json:"puffs"`
}

type profileSummary struct {
	Name string `json:"name"`
	Pool int    `json:"pool"`
}

type nodeSummary struct {
	Name    string   `json:"name"`
	Profile string   `json:"profile"` // "" means the base profile
	Deps    []string `json:"deps"`    // "puff(on:condition)" per edge
}

var validateCmd = &cobra.Command{
	Use:   "validate",
	Short: "parse the workspace and build the graph, reporting the expanded node set",
	Long: `parse the workspace and build the graph, reporting the expanded node set.

--json prints the same information as structured data instead of the
human-readable table.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		asJSON, err := cmd.Flags().GetBool("json")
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

		members, err := workspace.DiscoverMembers(root.Dir)
		if err != nil {
			return err
		}

		g, err := graph.Build(root)
		if err != nil {
			return fmt.Errorf("building graph: %w", err)
		}

		report := buildValidateReport(rootPath, root, members, g)

		if asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(report)
		}
		printValidateReport(report)
		return nil
	},
}

func buildValidateReport(rootPath string, root *workspace.Root, members map[string]*workspace.Root, g *graph.Graph) validateReport {
	report := validateReport{
		WorkspaceRoot: rootPath,
		OnFailure:     string(root.EffectiveOnFailure()),
	}
	base := root.BaseProfile()
	report.BaseProfile = profileSummary{Name: base.Name, Pool: base.Pool}

	memberNames := make([]string, 0, len(members))
	for name := range members {
		memberNames = append(memberNames, name)
	}
	sort.Strings(memberNames)
	for _, name := range memberNames {
		puffNames := make([]string, 0, len(members[name].Puffs))
		for pn := range members[name].Puffs {
			puffNames = append(puffNames, pn)
		}
		sort.Strings(puffNames)
		report.Members = append(report.Members, memberSummary{Path: name, Puffs: puffNames})
	}

	nodeNames := make([]string, 0, len(g.Nodes))
	for name := range g.Nodes {
		nodeNames = append(nodeNames, name)
	}
	sort.Strings(nodeNames)
	for _, name := range nodeNames {
		n := g.Nodes[name]
		deps := make([]string, 0, len(n.Edges))
		for _, e := range n.Edges {
			deps = append(deps, fmt.Sprintf("%s(on:%s)", e.Puff, e.EffectiveCondition()))
		}
		report.Nodes = append(report.Nodes, nodeSummary{
			Name:    name,
			Profile: n.Puff.Profile,
			Deps:    deps,
		})
	}
	return report
}

func printValidateReport(r validateReport) {
	fmt.Printf("workspace root: %s\n\n", r.WorkspaceRoot)

	if len(r.Members) > 0 {
		fmt.Println("members:")
		for _, m := range r.Members {
			fmt.Printf("  %s (%d puffs: %v)\n", m.Path, len(m.Puffs), m.Puffs)
		}
		fmt.Println()
	}

	fmt.Printf("on_failure: %s\n", r.OnFailure)
	fmt.Printf("base profile %q: pool=%d\n\n", r.BaseProfile.Name, r.BaseProfile.Pool)

	fmt.Printf("graph: %d node(s)\n", len(r.Nodes))
	for _, n := range r.Nodes {
		profile := n.Profile
		if profile == "" {
			profile = "(base)"
		}
		fmt.Printf("  - %-28s profile=%-12s deps=%v\n", n.Name, profile, n.Deps)
	}
}

func init() {
	validateCmd.Flags().Bool("json", false, "print as structured JSON instead of the human table")
	rootCmd.AddCommand(validateCmd)
}
