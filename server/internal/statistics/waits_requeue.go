package statistics

import (
	"context"
	"time"
)

// requeueWaits counts completed waits at the time of the next lease.
func requeueWaits(ctx context.Context, all map[int64]*waitJob, p Period, project string) (map[string]any, error) {
	entries := []waitEntry{}
	for _, j := range all {
		if project != "" && j.Repo != project {
			continue
		}
		var queued time.Time
		leased := false
		for _, e := range j.Events {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if e.Kind == "leased" {
				if leased && !queued.IsZero() && !e.At.Before(queued) && !e.At.Before(p.From) && e.At.Before(p.To) {
					duration := float64(e.At.Sub(queued)) / float64(time.Millisecond)
					entries = append(entries, waitEntry{Repo: j.Repo, Duration: &duration, Parts: map[string]float64{}})
				}
				leased, queued = true, time.Time{}
				continue
			}
			if !leased {
				continue
			}
			state, ok := waitTransition(e)
			if !ok {
				continue
			}
			if e.Kind == "lease_expired" && e.Data["to"] != "queued" {
				queued = time.Time{}
				continue
			}
			if state.Status == "queued" {
				if queued.IsZero() {
					queued = e.At
				}
			} else {
				queued = time.Time{}
			}
		}
	}
	return waitReport(entries, nil), nil
}
