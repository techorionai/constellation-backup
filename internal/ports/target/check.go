package target

import "context"

// Checker is an optional part of a target. A target that has it can check its
// settings and its access rights before the first backup (decision D12 of
// plan 002).
type Checker interface {
	// Check returns an error if the target cannot store sets.
	Check(ctx context.Context) error
}
