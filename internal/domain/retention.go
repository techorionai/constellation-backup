package domain

import "sort"

// Prunable returns the IDs of the sets that prune deletes (decision D18).
func Prunable(sets []Set, keep int) []SetID {
	sorted := append([]Set(nil), sets...)
	sort.Slice(sorted, func(i, j int) bool { return CompareIDs(sorted[i].ID, sorted[j].ID) > 0 })

	var complete, partial []Set
	for _, s := range sorted {
		switch s.State {
		case StateComplete:
			complete = append(complete, s)
		case StatePartial:
			partial = append(partial, s)
		case StateIncomplete:
		}
	}
	keepIDs := map[SetID]bool{}
	var oldestKept SetID
	for i, s := range complete {
		if i < keep {
			keepIDs[s.ID] = true
			oldestKept = s.ID
		}
	}
	kept := 0
	for _, s := range partial {
		if kept >= keep {
			break
		}
		if oldestKept != "" && CompareIDs(s.ID, oldestKept) < 0 {
			continue
		}
		keepIDs[s.ID] = true
		kept++
	}
	var newest SetID
	for _, s := range sorted {
		if s.State != StateIncomplete {
			newest = s.ID
			break
		}
	}
	var out []SetID
	for _, s := range sorted {
		switch {
		case keepIDs[s.ID]:
		case s.State == StateIncomplete:
			if newest != "" && CompareIDs(s.ID, newest) < 0 {
				out = append(out, s.ID)
			}
		default:
			out = append(out, s.ID)
		}
	}
	return out
}
