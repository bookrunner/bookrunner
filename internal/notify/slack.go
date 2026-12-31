package notify

import (
	"fmt"
	"strings"
	"time"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
)

func slackText(cluster string, event pendingEvent) string {
	line := slackLine(event)
	if cluster != "" {
		line = "[" + slackEscape(cluster) + "] " + line
	}
	if event.kind == "finished" && event.count <= 1 || event.kind == "paused" {
		if msg := slackEscape(event.message); msg != "" {
			line += "\n" + cutEscaped(msg, 3000)
		}
	}
	return line
}

func slackLine(event pendingEvent) string {
	switch event.kind {
	case "finished":
		if event.count > 1 {
			verb := "rejected"
			if event.phase == v1alpha1.PhaseExpired {
				verb = "expired"
			}
			return fmt.Sprintf("%d runs of %s %s: %s", event.count, slackEscape(event.runbookName), verb, slackEscape(event.reason))
		}
		run := slackRun(event)
		info := slackInfo(event)
		switch event.phase {
		case v1alpha1.PhaseSucceeded:
			return "Succeeded: " + run + info
		case v1alpha1.PhaseSkipped:
			return "Nothing to do: " + run + info
		case v1alpha1.PhaseFailed:
			text := "Failed: " + run + info + ". " + slackEscape(event.reason)
			if event.exitCode != nil {
				text += fmt.Sprintf(", exit code %d", *event.exitCode)
			}
			return text
		case v1alpha1.PhaseRejected:
			return "Rejected: " + run + ". " + slackEscape(event.reason)
		case v1alpha1.PhaseExpired:
			return "Expired: " + run + ". " + slackEscape(event.reason)
		}
	case "outcome":
		run := slackRun(event)
		switch event.outcome {
		case v1alpha1.OutcomeResolved:
			if event.clearedDuring {
				return "Alert cleared during " + run
			}
			return "Alert cleared " + slackEscape(event.clearAfter) + " after " + run
		case v1alpha1.OutcomeNotResolved:
			return "Alert did not clear within " + slackEscape(event.resolveWithin) + " after " + run
		case v1alpha1.OutcomeAlreadyResolved:
			return "Alert had already cleared before " + run
		}
	case "paused":
		return "Paused: " + slackEscape(event.runbookName) + ". Owner: " + slackEscape(event.owner)
	case "resumed":
		if event.reason == "SpecChanged" {
			return "Resumed: " + slackEscape(event.runbookName) + ", because it was changed"
		}
		return "Resumed: " + slackEscape(event.runbookName) + ", on request"
	}
	return event.kind
}

func slackRun(event pendingEvent) string {
	if event.targetKind != "" && event.targetNS != "" && event.targetName != "" {
		return slackEscape(event.runbookName) + " on " + slackEscape(event.targetKind) + " " + slackEscape(event.targetNS) + "/" + slackEscape(event.targetName)
	}
	if event.paramText != "" {
		return slackEscape(event.runbookName) + " with " + slackEscape(event.paramText)
	}
	return slackEscape(event.runbookName)
}

func slackInfo(event pendingEvent) string {
	switch {
	case event.mode != "" && event.duration != "":
		return " (" + slackEscape(event.mode) + ", " + slackEscape(event.duration) + ")"
	case event.mode != "":
		return " (" + slackEscape(event.mode) + ")"
	case event.duration != "":
		return " (" + slackEscape(event.duration) + ")"
	default:
		return ""
	}
}

func formatDuration(start, finish time.Time) string {
	if start.IsZero() || finish.IsZero() {
		return ""
	}
	sec := int(finish.Sub(start).Seconds())
	if sec < 0 {
		sec = 0
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%dm%ds", h, m, s)
	case m > 0:
		return fmt.Sprintf("%dm%ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

func slackEscape(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	return value
}

func cutEscaped(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	cut := string(runes[:limit])
	if i := strings.LastIndex(cut, "&"); i >= 0 && !strings.Contains(cut[i:], ";") {
		cut = cut[:i]
	}
	return cut
}
