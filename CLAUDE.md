# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

Bookrunner runs reviewed runbooks as Kubernetes Jobs, starting with those triggered by Alertmanager alerts. Go module `github.com/bookrunner/bookrunner`, API group `bookrunner.github.io/v1alpha1`.

## Commands

Tools expected on PATH: `controller-gen` (v0.19.0 in CI), `setup-envtest`, `golangci-lint` (v2), `helm`, and for e2e Docker + `kind`.

- `make test`: all tests, using `envtest` (K8s 1.32.0 binaries via `setup-envtest`, installed into `bin/k8s`). Run `make envtest` once first to download them. No Jobs are actually run.
- Single test: `KUBEBUILDER_ASSETS="$(setup-envtest use 1.32.0 --bin-dir bin/k8s -p path)" go test ./internal/controller -run TestName`. Packages that don't use envtest (e.g. `internal/rules`) run with plain `go test`.
- `make lint`: golangci-lint (includes `depguard` isolation rules, see below).
- `make generate`: regenerates deepcopy code and CRDs from `api/v1alpha1`, then copies CRDs into `charts/bookrunner-crds/templates/`.
- `make verify-generate`: `generate` plus `git diff --exit-code`; CI fails if generated files are stale.
- `make chart-lint`: `helm lint` on both charts.
- `make e2e`: kind-based end-to-end test (`test/e2e/e2e.sh`), separate from `make test`.
- `make ci`: verify-generate, lint, test, chart-lint.

## Architecture

Three services that **never call each other**. The `RunbookExecution` custom resource is the queue, audit record and result store between them.

- **Trigger service** (`cmd/trigger`, `internal/trigger`): receives Alertmanager webhooks (`internal/trigger/source/alertmanager`), routes via a routes ConfigMap, looks up the owner, and creates a `RunbookExecution`. Also serves `/explain/alertmanager` (dry routing, creates nothing). Shared steps (enrich, route, create) live in `internal/trigger/pipeline`, so new sources can be added without touching the controller. Webhook, explain and health on 8080/8081, metrics on 9090; requests over 1 MiB get 413.
- **Controller** (`cmd/controller`, `internal/controller`): watches `Runbook` and `RunbookExecution`; sets Runbook `Ready`, grants temporary per-run access (ServiceAccount, RoleBinding, ClusterRole check via SubjectAccessReview), takes a per-target Lease lock, creates the Job, records the result, then removes access and releases the lock. Leader election is on by default (Lease `bookrunner-controller` in `bookrunner-system`); tests disable it. Also runs retention deletion (every 1 min) and a leftover sweep (every 10 min).
- **Web UI** (`cmd/ui`, `internal/ui`): optional, read-only. Watches Runbooks and executions, strips scripts and unused annotations, and serves HTML on 8080 with health on 8081. Off by default in the chart.
- **Rules library** (`internal/rules`): pure functions deciding whether an execution may run. No Kubernetes client calls; the controller gathers facts (lock state, target, readiness) and passes them in, and the current time is an input so tests never sleep. A test enforces that this package doesn't import the Kubernetes client.
- **API types** (`api/v1alpha1`): source of truth for the CRDs. `zz_generated.deepcopy.go` and the CRD YAMLs in `config/crd/bases` and `charts/bookrunner-crds/templates` are generated; do not hand-edit them, change the types and run `make generate`.
- **Admission policies**: `config/admission/policies.yaml` and `charts/bookrunner/templates/admission.yaml`.
- **Charts**: `charts/bookrunner-crds` (CRDs) and `charts/bookrunner` (services, RBAC, network policy, alerts). Routes ConfigMap and webhook token Secret are deliberately not in the chart.

### Namespaces

The runbooks namespace and the services' namespace are configurable (`--runbooks-namespace`, `--system-namespace` on all three binaries; chart values `namespaces.runbooks` and `namespaces.system`). Defaults are `runbooks` and `bookrunner-system`, and both may be the same namespace. In the controller, `NamespaceRunbooks` is a package variable set once by `controller.Configure`; never hardcode either name. The chart adds both namespaces to the protected list itself.

`/company/` is git-ignored and holds our site-specific deployment files (values, Dockerfiles, routes, runbooks). Never commit anything from it, and keep site-specific values out of the chart.

### Import isolation (enforced)

`internal/trigger` + `cmd/trigger` must not import `internal/controller` or `cmd/controller`, and vice versa. `internal/ui` + `cmd/ui` must not import the controller, the trigger service or `internal/notify`, and those must not import the UI. Enforced by `depguard` in `.golangci.yml` and by `internal/isolation_test.go`. Shared code belongs in `api/` or `internal/rules`, not in either service.

### Lifecycle details worth knowing

The controller's execution lifecycle is multi-step and annotation-driven: the intended final phase is stored in `bookrunner.github.io/pending-result` until access is removed and pods have stopped, then the final phase is written, then the Lease is released (result first, then unlock). Other annotations: `job-named-at`, `image-pull-error`. Read `specs/assumptions-mvp.md` before changing timeouts, lock takeover, or failure-reason selection.

## Specs are the source of truth

- `specs/contracts.md` defines exact behaviour (rule order, phases and reasons, locking, restarts, route config, HTTP responses). **It wins over every other document.**
- `specs/assumptions-mvp.md`: implementation choices made on top of the contracts.
- `specs/design.md`: rationale and architecture; `specs/development-plan.md`: ten-chunk plan.
- `specs/sample-runbooks.yaml`, `specs/sample-executions.yaml`: samples.

When behaviour changes, update the relevant spec in the same change.

## Images

`Dockerfile.controller`, `Dockerfile.trigger`, `Dockerfile.ui`, `Dockerfile.runbook-tools` build `ghcr.io/bookrunner/{controller,trigger,ui,runbook-tools}`; these are not yet published, so build and load locally (kind) for e2e.
