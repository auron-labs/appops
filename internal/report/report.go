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

// New returns a report that writes to w.
func New(w io.Writer) *Report { return &Report{w: w} }

// Section starts a group of resources.
func (r *Report) Section(name string) { _, _ = fmt.Fprintf(r.w, "==> %s\n", name) }

// Foundf reports a resource that is in place.
func (r *Report) Foundf(format string, args ...any) { r.linef("found  ", format, args...) }

// Missingf reports a resource that is not in place and counts it.
func (r *Report) Missingf(format string, args ...any) {
	r.missing++
	r.linef("missing", format, args...)
}

// Didf reports a change the run made.
func (r *Report) Didf(format string, args ...any) { r.linef("done   ", format, args...) }

// Notef reports something worth knowing that needs no action from the run.
func (r *Report) Notef(format string, args ...any) { r.linef("note   ", format, args...) }

// MissingCount is how many resources were reported missing.
func (r *Report) MissingCount() int { return r.missing }

func (r *Report) linef(label, format string, args ...any) {
	_, _ = fmt.Fprintf(r.w, "    %s %s\n", label, fmt.Sprintf(format, args...))
}
