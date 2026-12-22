package main

// Only project the local snapshot. This code path does not register
// project handles, contact fleet nodes, or expose session transcripts.
func (w *workbench) viewerState(state M) {
	rows := []M{}
	for _, job := range state["tasks"].([]M) {
		item := M{"projectId": clusterChecksum([]byte(str(job["localRoot"])))[:16]}
		for _, key := range []string{"id", "project", "title", "phase", "group", "reason", "advice", "history", "progress", "base"} {
			item[key] = job[key]
		}
		rows = append(rows, item)
	}
	for key := range state {
		switch key {
		case "service", "scheduler", "encrypted":
		default:
			delete(state, key)
		}
	}
	for _, key := range []string{"terminals", "skills", "accounts", "projects", "receipts"} {
		state[key] = []M{}
	}
	state["tasks"] = rows
	state["readOnly"] = true
	w.workflowState(state)
}
