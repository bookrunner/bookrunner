// Package rules evaluates whether a RunbookExecution may run.
//
// The functions are pure: they make no Kubernetes calls. The controller reads
// the cluster and passes the facts in. The current time is an input, so tests
// never wait.
package rules
