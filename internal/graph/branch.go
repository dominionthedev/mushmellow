package graph

import (
	"fmt"
	"sort"
	"strings"

	"github.com/dominionthedev/mushmellow/internal/puff"
)

// ExpandPuff clones base and applies overrides as a named branch
// variant. This is the single mechanism behind both static
// (parse-time, matrix-declared) and on-demand (CLI-driven, ephemeral)
// branching — they must never diverge into separate code paths.
func ExpandPuff(base puff.Puff, branchName string, overrides map[string]string, ephemeral bool) puff.Puff {
	clone := base
	clone.Name = fmt.Sprintf("%s@%s", base.Name, branchName)
	clone.Branch = nil // expanded puffs are concrete, not templates
	clone.BranchOverrides = overrides
	clone.BranchName = branchName
	clone.BranchEphemeral = ephemeral

	// DependsOn is a slice; copy it so mutating one variant's edges
	// (during cascade rewriting) never aliases another variant's.
	if base.DependsOn != nil {
		clone.DependsOn = append([]puff.DependsOn(nil), base.DependsOn...)
	}
	return clone
}

// branchCombo is one expansion point: a name plus its concrete field
// overrides, e.g. "env-A" -> {"CARGO_TARGET_DIR": ".../env-A"}.
type branchCombo struct {
	name      string
	overrides map[string]string
}

// expandMatrix turns a BranchSpec (field -> list of values) into the
// cartesian product of combos, each with a deterministic, readable
// branch name. v0.1 note: a single-field matrix (the common case —
// one puff, one overridden field, e.g. env) is fully supported.
// Multi-field matrices produce the full cartesian product but the
// resulting name is a join of every field=value pair, which gets
// unwieldy past two fields — acceptable for now, revisit if a real
// workflow needs three+ dimensions.
func expandMatrix(spec *puff.BranchSpec) []branchCombo {
	if spec == nil || len(spec.Overrides) == 0 {
		return nil
	}

	fields := make([]string, 0, len(spec.Overrides))
	for f := range spec.Overrides {
		fields = append(fields, f)
	}
	sort.Strings(fields) // deterministic order -> deterministic names

	combos := []branchCombo{{name: "", overrides: map[string]string{}}}
	for _, field := range fields {
		values := spec.Overrides[field]
		var next []branchCombo
		for _, c := range combos {
			for _, v := range values {
				ov := make(map[string]string, len(c.overrides)+1)
				for k, val := range c.overrides {
					ov[k] = val
				}
				ov[field] = v
				name := v
				if c.name != "" {
					name = c.name + "-" + v
				}
				next = append(next, branchCombo{name: name, overrides: ov})
			}
		}
		combos = next
	}

	for i := range combos {
		combos[i].name = sanitizeBranchName(combos[i].name)
	}
	return combos
}

// ExpandOnDemand creates a single ephemeral branch variant of an
// existing node, for the CLI-driven case ("run this puff once with
// these overrides") rather than a yaml-declared matrix. It reuses
// ExpandPuff, the same mechanism static branching uses, so the two
// never diverge into separate code paths.
//
// Scope note: this branches exactly the named target, invoked
// directly - it does not cascade to whatever might depend on it.
// Static branching cascades because a downstream puff might be
// invoked while an upstream branched matrix puff needs to fan out
// underneath it; on-demand branching's actual use case (run.go's
// --branch flag) is "run this one puff differently right now," where
// the target IS the branched puff. Since graph.Closure only walks
// upstream from whatever name is invoked, a cascade to downstream
// consumers would never even be reached unless someone invoked a
// puff further downstream instead - a real but rarer case, not
// handled here. If that need shows up, this is where to extend it,
// using the same downstreamOf/cascade logic expandBranches already
// has - not a new mechanism.
func (g *Graph) ExpandOnDemand(targetName string, overrides map[string]string) (string, error) {
	node, ok := g.Nodes[targetName]
	if !ok {
		return "", fmt.Errorf("unknown puff %q", targetName)
	}
	if len(overrides) == 0 {
		return "", fmt.Errorf("no overrides given")
	}

	branchName := onDemandBranchName(overrides)
	newPuffName := fmt.Sprintf("%s@%s", targetName, branchName)
	if _, exists := g.Nodes[newPuffName]; exists {
		// Extremely unlikely (would require the exact same override
		// set already existing as a static branch name), but fail
		// loudly rather than silently aliasing two different puffs.
		return "", fmt.Errorf("branch name %q collides with an existing puff", newPuffName)
	}

	variant := ExpandPuff(node.Puff, branchName, overrides, true)
	g.Nodes[newPuffName] = &Node{
		Puff:  variant,
		Edges: append([]puff.DependsOn(nil), node.Edges...), // same upstream deps, unchanged
	}
	return newPuffName, nil
}

// onDemandBranchName builds a deterministic, readable name from an
// arbitrary override map (CLI flags have no inherent order, so the
// keys are sorted first).
func onDemandBranchName(overrides map[string]string) string {
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"-"+overrides[k])
	}
	return sanitizeBranchName(strings.Join(parts, "_"))
}

// sanitizeBranchName makes an override value safe as a branch label
// and, by extension, part of a puff name (base@branch). Values
// containing path separators (a real risk - override values are
// often paths, as in the CARGO_TARGET_DIR case) are flattened rather
// than left to silently produce a name with embedded "/". Used by
// both static (matrix) and on-demand branch naming.
func sanitizeBranchName(s string) string {
	s = strings.ToLower(s)
	s = strings.NewReplacer(
		" ", "-",
		"_", "-",
		"/", "-",
		"\\", "-",
	).Replace(s)
	return s
}
