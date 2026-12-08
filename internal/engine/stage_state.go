package engine

import (
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

// SessionEndStatuses (stage_state.SESSION_END_STATUSES).
var SessionEndStatuses = []string{"completed", "failed", "stopped", "error"}

// CanonicalStage maps legacy stage ids after trimming (stage_state.canonical_stage).
func CanonicalStage(id string) string { return browserapi.CanonicalStage(strings.TrimSpace(id)) }

// SettleStageStates marks stages left "running" by an ended session as stopped (or failed after
// an error). Returns true when anything changed.
func SettleStageStates(stageStates M, sessionStatus, finishedAt string) bool {
	final := "stopped"
	if sessionStatus == "failed" || sessionStatus == "error" {
		final = "failed"
	}
	changed := false
	for _, v := range stageStates {
		st := AsMap(v)
		if st == nil || st["status"] != "running" {
			continue
		}
		st["status"] = final
		if !jsonval.Bool(st["finished_at"]) {
			st["finished_at"] = finishedAt
		}
		if final == "stopped" {
			st["detail"] = "Stopped before the stage finished"
		} else if !jsonval.Bool(st["detail"]) {
			st["detail"] = "Session ended with an error"
		}
		changed = true
	}
	return changed
}
