package admin

import "strconv"

// attentionItem is one reason a server needs an operator's attention. Kind is
// a stable identifier for styling and tests; Label is the short display text.
type attentionItem struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

// Attention lists what needs review on this server, most urgent first: an
// undefined internal route or a failed check stops every call, stale manual
// reads are excluded from batches, unclassified tools wait for review, and tools
// the server no longer offers can be removed from the list.
// Tools whose catalog is not loaded are not listed: that is the normal state
// after a restart, not a problem.
func (sv serverView) Attention() []attentionItem {
	var out []attentionItem
	if sv.RouteUndefined {
		out = append(out, attentionItem{"route_undefined", "Route undefined"})
	}
	if sv.Failed != "" {
		out = append(out, attentionItem{"check_failed", "Check failed"})
	}
	if sv.StaleReads > 0 {
		out = append(out, attentionItem{"stale_reads", plural(sv.StaleReads, "stale read", "stale reads")})
	}
	// Unclassified also counts stale reads; list each tool once.
	if n := sv.Unclassified - sv.StaleReads; n > 0 {
		out = append(out, attentionItem{"unclassified", strconv.Itoa(n) + " unclassified"})
	}
	if sv.RemovedTools > 0 {
		out = append(out, attentionItem{"removed_tools", strconv.Itoa(sv.RemovedTools) + " removed"})
	}
	return out
}

// NotChecked reports that no tool catalog is loaded, as after a restart, so
// stale and unclassified tools cannot be shown. It is not a reason for
// attention; it only keeps an unverified server from looking healthy.
func (sv serverView) NotChecked() bool {
	return sv.BatchClassified && !sv.CatalogKnown && sv.Failed == ""
}

// OpenGroup names the tool group shown expanded on first render: tools that
// wait for review first, otherwise the first group that has any tools.
func (sv serverView) OpenGroup() string {
	counts := map[string]int{}
	for _, t := range sv.Tools {
		counts[t.OperationKind]++
	}
	for _, kind := range []string{"unknown", "read", "write"} {
		if counts[kind] > 0 {
			return kind
		}
	}
	return "read"
}

// Attention lists what a restricted client may not expect: a key with no
// selected tools, or selected tools it cannot use (withheld by global switches
// or, for legacy tool modes, missing an argument grant).
// Shared (legacy) access follows global switches and has no selected list.
func (k keyView) Attention() []attentionItem {
	if k.Legacy {
		return nil
	}
	if k.Configured == 0 {
		return []attentionItem{{"no_tools", "No tools"}}
	}
	if n := k.Configured - k.Effective; n > 0 {
		return []attentionItem{{"unavailable", strconv.Itoa(n) + " unavailable"}}
	}
	return nil
}

// HasConstraints reports whether any tool in the group has argument
// constraints; the column is left out when none does.
func (g permissionGroup) HasConstraints() bool {
	for _, r := range g.Rows {
		if r.Constraints != "" {
			return true
		}
	}
	return false
}
