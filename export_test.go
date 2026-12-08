package cron

import "time"

// WithClock is spec with its cron process reading the wall clock from now.
func WithClock(spec Spec, now func() time.Time) Spec {
	spec.now = now
	return spec
}
