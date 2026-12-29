package tools

import (
	"fmt"
	"strconv"
	"strings"
)

// What every write and delete answers beside what it changed. A write takes dry_run and says what it would do; a delete, and going back to a
// snapshot, do nothing without confirm and say what would be lost.

// changed is what a write answers of what it did, or of what it would do on a dry run.
type changed struct {
	Changes []string `json:"changes"           jsonschema:"what was done, in words; empty when nothing needed doing"`
	DryRun  bool     `json:"dry_run,omitempty" jsonschema:"nothing was done: changes says what would be"`
	Note    string   `json:"note,omitempty"    jsonschema:"anything more the change needs said, such as why nothing needed doing"`
}

// did notes one change, said as it would be on a dry run or as it was done otherwise.
func (c *changed) did(would, done string, args ...any) {
	said := done
	if c.DryRun {
		said = would
	}

	c.Changes = append(c.Changes, fmt.Sprintf(said, args...))
}

// noted adds to the note.
func (c *changed) noted(format string, args ...any) {
	c.Note = sentences(c.Note, fmt.Sprintf(format, args...))
}

// removal is what a delete answers: what it would take away, and whether it did.
type removal struct {
	WouldGo []string `json:"would_go,omitempty" jsonschema:"what removing it takes away; absent once it is removed"`
	Removed bool     `json:"removed"            jsonschema:"whether it was removed: without confirm nothing is"`
	Note    string   `json:"note,omitempty"     jsonschema:"anything more the removal needs said, such as what confirm does"`
}

// goes notes something the delete would take away.
func (r *removal) goes(format string, args ...any) {
	r.WouldGo = append(r.WouldGo, fmt.Sprintf(format, args...))
}

// done marks the delete made: what would go has gone.
func (r *removal) done() {
	r.Removed, r.WouldGo = true, nil
}

// sentences is two notes as one.
func sentences(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}

	return strings.TrimSuffix(a, ".") + ". " + b
}

// named is a guest as a sentence names it: 100 (web).
func (g guestRef) named() string {
	if g.Name == "" {
		return strconv.FormatInt(g.VMID, 10)
	}

	return fmt.Sprintf("%d (%s)", g.VMID, g.Name)
}
