package app

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

func writeHumanTaskList(writer io.Writer, view taskListView) int {
	var output strings.Builder
	fmt.Fprintf(&output, "Tasks (%d)\n", view.Total)
	output.WriteString("ID | TITLE | STATUS | WORKER | BRANCH | WORKTREE | CONDITION\n")
	for _, task := range view.Tasks {
		fmt.Fprintf(&output, "%s | %s | %s | %s | %s | %s | %s\n",
			humanText(task.ID),
			humanText(task.Title),
			humanText(task.Status),
			humanText(task.Worker),
			humanText(task.Branch),
			humanText(task.WorktreePath),
			humanText(task.Condition),
		)
	}
	fmt.Fprintf(&output, "Total: %d\n", view.Total)
	return writeHuman(writer, output.String())
}

func writeHumanTaskDetail(writer io.Writer, view taskDetailView) int {
	var output strings.Builder
	output.WriteString("Task\n")
	appendTaskFields(&output, "  ", view.Task)

	fmt.Fprintf(&output, "Resources (%d)\n", len(view.Resources))
	if len(view.Resources) == 0 {
		output.WriteString("  none\n")
	} else {
		for index, resource := range view.Resources {
			fmt.Fprintf(&output, "  Resource %d\n", index+1)
			appendResourceFields(&output, "    ", resource)
		}
	}

	fmt.Fprintf(&output, "Executions (%d)\n", len(view.Executions))
	if len(view.Executions) == 0 {
		output.WriteString("  none\n")
	} else {
		for index, execution := range view.Executions {
			fmt.Fprintf(&output, "  Execution %d\n", index+1)
			appendExecutionFields(&output, "    ", execution)
		}
	}
	return writeHuman(writer, output.String())
}

func writeHuman(writer io.Writer, text string) int {
	if _, err := io.WriteString(writer, text); err != nil {
		return 1
	}
	return 0
}

func appendTaskFields(output *strings.Builder, indent string, task taskView) {
	appendTextField(output, indent, "id", task.ID)
	appendTextField(output, indent, "title", task.Title)
	appendTextField(output, indent, "status", task.Status)
	appendTextField(output, indent, "worker", task.Worker)
	appendTextField(output, indent, "branch", task.Branch)
	appendTextField(output, indent, "base_revision", task.BaseRevision)
	appendTextField(output, indent, "worktree_path", task.WorktreePath)
	appendTextField(output, indent, "condition", task.Condition)
	appendTextField(output, indent, "reason", task.Reason)
	appendTextField(output, indent, "activity", task.Activity)
	appendTextField(output, indent, "result", task.Result)
	if task.Disposition != "" {
		appendTextField(output, indent, "disposition", task.Disposition)
		appendTextField(output, indent, "disposition_reason", task.DispositionReason)
		appendTextField(output, indent, "disposition_revision", fmt.Sprintf("%d", task.DispositionRevision))
	}
	// Task-level Git flags are legacy facts with no v2 setter; show them only when set.
	if task.Committed || task.Dirty || task.Untracked {
		appendBoolField(output, indent, "committed", task.Committed)
		appendBoolField(output, indent, "dirty", task.Dirty)
		appendBoolField(output, indent, "untracked", task.Untracked)
	}
	appendTextField(output, indent, "recovery_debt", task.RecoveryDebt)
	appendTextField(output, indent, "warnings", task.Warnings)
	appendTextField(output, indent, "archive_state", task.ArchiveState)
	appendTextField(output, indent, "cleanup_state", task.CleanupState)
	appendTextField(output, indent, "worktree_cleanup_state", task.WorktreeCleanupState)
	appendTextField(output, indent, "credential_cleanup_state", task.CredentialCleanupState)
	appendBoolField(output, indent, "cleanup_debt", task.CleanupDebt)
	appendTextField(output, indent, "agent", task.Agent)
	appendTextField(output, indent, "agent_command", task.AgentCommand)
	appendTextField(output, indent, "prompt_reference", task.PromptReference)
	appendTextField(output, indent, "working_context", task.WorkingContext)
	appendTextField(output, indent, "execution", task.Execution)
	if task.ExternalCompletion != nil {
		appendExternalCompletionFields(output, indent, task.ExternalCompletion)
	}
	if len(task.Metadata) > 0 {
		appendStringMapFields(output, indent, "metadata", task.Metadata)
	}
}

func appendResourceFields(output *strings.Builder, indent string, resource resourceListItem) {
	appendTextField(output, indent, "id", resource.ID)
	appendTextField(output, indent, "repository", resource.Repository)
	appendTextField(output, indent, "branch", resource.Branch)
	appendTextField(output, indent, "base_revision", resource.BaseRevision)
	appendTextField(output, indent, "worktree_path", resource.WorktreePath)
	appendTextField(output, indent, "head", resource.Head)
	// Resource Git flags are legacy facts with no v2 setter; `task check` derives live state.
	if resource.Committed || resource.Dirty || resource.Untracked {
		appendBoolField(output, indent, "committed", resource.Committed)
		appendBoolField(output, indent, "dirty", resource.Dirty)
		appendBoolField(output, indent, "untracked", resource.Untracked)
	}
	appendTextField(output, indent, "recovery_debt", resource.RecoveryDebt)
	appendTextField(output, indent, "archive_state", resource.ArchiveState)
	appendTextField(output, indent, "cleanup_state", resource.CleanupState)
	appendTextField(output, indent, "worktree_cleanup_state", resource.WorktreeCleanupState)
	appendTextField(output, indent, "credential_cleanup_state", resource.CredentialCleanupState)
	appendBoolField(output, indent, "cleanup_debt", resource.CleanupDebt)
	appendStringMapFields(output, indent, "metadata", resource.Metadata)
	appendStringListFields(output, indent, "external_urls", resource.ExternalURLs)
}

func appendExecutionFields(output *strings.Builder, indent string, execution executionView) {
	appendTextField(output, indent, "id", execution.ID)
	appendTextField(output, indent, "provenance", execution.Provenance)
	appendTextField(output, indent, "revision", fmt.Sprintf("%d", execution.Revision))
	appendTextField(output, indent, "task_id", execution.TaskID)
	appendTextField(output, indent, "label", execution.Label)
	appendTextField(output, indent, "target", execution.Target)
	appendTextField(output, indent, "command", execution.Command)
	appendTextField(output, indent, "requirements", execution.Requirements)
	appendTextField(output, indent, "resource_id", execution.ResourceID)
	appendTextField(output, indent, "working_directory", execution.WorkingDirectory)
	appendTextField(output, indent, "status", execution.Status)
	appendTextField(output, indent, "condition", execution.Condition)
	appendTextField(output, indent, "reason", execution.Reason)
	appendTextField(output, indent, "activity", execution.Activity)
	appendTextField(output, indent, "result", execution.Result)
	appendTextField(output, indent, "tmux_window", execution.TmuxWindow)
	if execution.ProcessPID == 0 {
		appendTextField(output, indent, "process_pid", "")
	} else {
		appendTextField(output, indent, "process_pid", fmt.Sprintf("%d", execution.ProcessPID))
	}
	appendTextField(output, indent, "observation", execution.Observation)
	if len(execution.ExternalObservations) > 0 {
		fmt.Fprintf(output, "%sexternal_observations (%d)\n", indent, len(execution.ExternalObservations))
		for index, observation := range execution.ExternalObservations {
			fmt.Fprintf(output, "%sObservation %d\n", indent+"  ", index+1)
			appendTextField(output, indent+"    ", "source", observation.Source)
			appendTextField(output, indent+"    ", "observed_at", observation.ObservedAt.Format(time.RFC3339Nano))
			appendTextField(output, indent+"    ", "host_id", observation.HostID)
			appendTextField(output, indent+"    ", "boot_id", observation.BootID)
			appendTextField(output, indent+"    ", "process_state", observation.ProcessState)
			appendTextField(output, indent+"    ", "result", observation.Result)
			appendTextField(output, indent+"    ", "detail", observation.Detail)
		}
	}
	if execution.ExternalCompletion != nil {
		appendExternalCompletionFields(output, indent, execution.ExternalCompletion)
	}
	if execution.HandoffDisposition != nil {
		appendTextField(output, indent, "handoff_successor_execution_id", execution.HandoffDisposition.SuccessorExecutionID)
		appendTextField(output, indent, "handoff_verified_at", execution.HandoffDisposition.VerifiedAt.Format(time.RFC3339Nano))
	}
	appendTextField(output, indent, "recovery_debt", execution.RecoveryDebt)
	appendTextField(output, indent, "archive_state", execution.ArchiveState)
	if len(execution.SessionReferences) > 0 {
		fmt.Fprintf(output, "%ssession_references (%d)\n", indent, len(execution.SessionReferences))
		for index, reference := range execution.SessionReferences {
			fmt.Fprintf(output, "%sSession %d\n", indent+"  ", index+1)
			appendTextField(output, indent+"    ", "tool", reference.Tool)
			appendTextField(output, indent+"    ", "session_id", reference.SessionID)
			appendTextField(output, indent+"    ", "reference_path", reference.ReferencePath)
		}
	}
}

func appendExternalCompletionFields(output *strings.Builder, indent string, completion *externalCompletionView) {
	appendTextField(output, indent, "external_completion_contract", completion.Contract)
	appendTextField(output, indent, "external_completion_result", completion.Result)
	appendTextField(output, indent, "external_completion_caller_id", completion.CallerID)
	appendTextField(output, indent, "external_completion_declared_at", completion.DeclaredAt.Format(time.RFC3339Nano))
}

func appendStringMapFields(output *strings.Builder, indent, name string, values map[string]string) {
	if len(values) == 0 {
		appendTextField(output, indent, name, "")
		return
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	fmt.Fprintf(output, "%s%s\n", indent, name)
	for _, key := range keys {
		appendTextField(output, indent+"  ", key, values[key])
	}
}

func appendStringListFields(output *strings.Builder, indent, name string, values []string) {
	if len(values) == 0 {
		appendTextField(output, indent, name, "")
		return
	}
	fmt.Fprintf(output, "%s%s (%d)\n", indent, name, len(values))
	for index, value := range values {
		appendTextField(output, indent+"  ", fmt.Sprintf("%d", index+1), value)
	}
}

func appendTextField(output *strings.Builder, indent, name, value string) {
	fmt.Fprintf(output, "%s%s: %s\n", indent, name, humanText(value))
}

func appendBoolField(output *strings.Builder, indent, name string, value bool) {
	fmt.Fprintf(output, "%s%s: %t\n", indent, name, value)
}

func humanText(value string) string {
	if value == "" {
		return "-"
	}
	return strings.NewReplacer(
		`\`, `\\`,
		"\n", `\n`,
		"\r", `\r`,
		"\t", `\t`,
		"|", `\|`,
	).Replace(value)
}
