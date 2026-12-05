package runtime

import "agentflow/internal/domain"

// Both exec and the official Seatbelt translator end in the same JSONL turn.
// Partial assistant output alone cannot complete an unattended node.
func (a *protocolAdapter) completeCodexWorkflow(message string, failed bool) {
	if !a.codexWorkflow || a.Finished() {
		return
	}
	if !failed {
		message = a.VisibleOutput()
	}
	a.recordResult(message, failed)
	level := "info"
	if failed {
		level = "error"
	}
	a.emit(domain.TelemetryEvent{Category: "lifecycle", Name: "agent.completed", Phase: "finish", Level: level, Message: message})
}

func (a *protocolAdapter) finishCodexWorkflow() {
	if a.codexWorkflow && !a.Finished() {
		a.completeCodexWorkflow("Codex exited before turn.completed", true)
	}
}
