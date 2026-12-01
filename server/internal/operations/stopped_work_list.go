package operations

import (
	"context"
	"time"
)

// AttentionForList supplies records only to the list snapshot, not the alerts API.
func (s *Service) AttentionForList(ctx context.Context, report func(string, time.Duration)) ([]any, error) {
	visible, err := s.AttentionWithTiming(ctx, report)
	if err != nil {
		return nil, err
	}
	records, err := s.StoppedWorkRecords(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		var generation any
		if r.Generation != nil {
			generation = *r.Generation
		}
		visible = append(visible, map[string]any{"kind": "stopped_work_record", "project": r.Project, "number": r.Number, "status": r.Status, "generation": generation, "nextActor": r.Actor, "nextAction": r.Action, "recheckAt": r.Deadline.UTC().Format(time.RFC3339Nano)})
	}
	return visible, nil
}
