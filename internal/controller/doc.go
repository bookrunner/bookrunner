// Package controller implements the Bookrunner controller.
// It must not import github.com/bookrunner/bookrunner/internal/trigger.
//
// The controller sets Runbook Ready, grants per-run access, locks each target,
// and moves executions through their lifecycle.
package controller
