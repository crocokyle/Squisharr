package scheduler

import (
	"time"

	"github.com/crocokyle/Squisharr/internal/db"
)

// ScheduleDecision describes whether a node is allowed to claim new jobs right now
// and what effective worker caps apply during the current scheduled hour.
type ScheduleDecision struct {
	Allowed bool
	State   string // "active", "scheduled_off", or "throttled"
	Caps    WorkerCounts
}

// EvaluateNodeSchedule evaluates a 7x24 NodeSchedule at timestamp now against baseCaps.
func EvaluateNodeSchedule(sched db.NodeSchedule, baseCaps WorkerCounts, now time.Time) ScheduleDecision {
	if !sched.Enabled {
		return ScheduleDecision{Allowed: true, State: "active", Caps: baseCaps}
	}
	evalTime := now
	if sched.TZOffsetMin != nil {
		// JS getTimezoneOffset() is minutes behind UTC (e.g. +480 for UTC-8).
		evalTime = now.UTC().Add(-time.Duration(*sched.TZOffsetMin) * time.Minute)
	}
	day := int(evalTime.Weekday())
	hour := evalTime.Hour()
	if day < 0 || day >= 7 || hour < 0 || hour >= 24 {
		return ScheduleDecision{Allowed: true, State: "active", Caps: baseCaps}
	}
	slot := sched.Days[day][hour]
	switch slot.Mode {
	case db.ScheduleOff:
		return ScheduleDecision{Allowed: false, State: "scheduled_off", Caps: WorkerCounts{}}
	case db.ScheduleCustom:
		capped := WorkerCounts{
			GPU: min(baseCaps.GPU, max(0, slot.GPU)),
			CPU: min(baseCaps.CPU, max(0, slot.CPU)),
			IO:  min(baseCaps.IO, max(0, slot.IO)),
		}
		if capped.GPU == 0 && capped.CPU == 0 && capped.IO == 0 {
			return ScheduleDecision{Allowed: false, State: "scheduled_off", Caps: WorkerCounts{}}
		}
		state := "active"
		if capped != baseCaps {
			state = "throttled"
		}
		return ScheduleDecision{Allowed: true, State: state, Caps: capped}
	default:
		return ScheduleDecision{Allowed: true, State: "active", Caps: baseCaps}
	}
}

// GetNodeScheduleDecision loads the stored schedule for nodeID and evaluates it at now.
func (s *Scheduler) GetNodeScheduleDecision(nodeID string, baseCaps WorkerCounts, now time.Time) ScheduleDecision {
	if s.store == nil {
		return ScheduleDecision{Allowed: true, State: "active", Caps: baseCaps}
	}
	sched, err := s.store.GetNodeSchedule(nodeID)
	if err != nil {
		return ScheduleDecision{Allowed: true, State: "active", Caps: baseCaps}
	}
	return EvaluateNodeSchedule(sched, baseCaps, now)
}
