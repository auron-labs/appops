// Package report prints what a run found, what is missing and what it did.
package report

import (
	"fmt"
	"io"
)

// Report writes one line per resource and counts the ones still missing.
type Report struct {
	w       io.Writer
	missing int
}

func New(w io.Writer) *Report { return &Report{w: w} }

// Section starts a group of resources.
func (r *Report) Section(name string) { fmt.Fprintf(r.w, "==> %s\n", name) }

// Found reports a resource that is in place.
func (r *Report) Found(format string, args ...any) { r.line("found  ", format, args...) }

// Missing reports a resource that is not in place and counts it.
func (r *Report) Missing(format string, args ...any) {
	r.missing++
	r.line("missing", format, args...)
}

// Did reports a change the run made.
func (r *Report) Did(format string, args ...any) { r.line("done   ", format, args...) }

// Note reports something worth knowing that needs no action from the run.
func (r *Report) Note(format string, args ...any) { r.line("note   ", format, args...) }

// MissingCount is how many resources were reported missing.
func (r *Report) MissingCount() int { return r.missing }

func (r *Report) line(label, format string, args ...any) {
	fmt.Fprintf(r.w, "    %s %s\n", label, fmt.Sprintf(format, args...))
}
