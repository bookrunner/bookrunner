# Bookrunner: development plan

Bookrunner runs reviewed runbooks in Kubernetes, starting with those triggered by alerts. This plan splits the first release into ten chunks across four milestones. Milestones 1 to 3 need no Kubernetes cluster. Milestone 4 adds one end-to-end test in `kind`, and real clusters come only with the rollout after development.

The architecture and the reasons behind it are in the design document, *Bookrunner: high-level design*. Exact behaviour is defined in `contracts.md`, which wins if the documents disagree.

| Item | Value |
|---|---|
| Repository and Go module | `github.com/bookrunner/bookrunner` |
| API group and version | `bookrunner.github.io/v1alpha1` |
| Images | `ghcr.io/bookrunner/controller`, `ghcr.io/bookrunner/trigger`, `ghcr.io/bookrunner/runbook-tools` |
| License | Apache License 2.0 |

## Overview

| Milestone | Chunk | Size | Needs | Tested with |
|---|---|---|---|---|
| 1. Types and rules | 1. Types and CRDs | S | – | Unit tests |
| | 2. Rules library | M | 1 | Unit tests |
| 2. Controller | 3. Execution lifecycle | M | 2 | `envtest` |
| | 4. Access per run | M | 3 | `envtest` |
| | 5. Locks and restarts | L | 3 | `envtest` |
| | 6. Admission policies | S | 4 | `envtest` |
| 3. Trigger service | 7. Webhook and routing | M | 1 | Sample webhook requests, `envtest` |
| | 8. Owner lookup | S | 7 | `envtest` |
| 4. First release | 9. Packaging | M | 5, 6, 8 | Chart checks in CI |
| | 10. End-to-end test | M | 9 | `kind` |

Sizes compare effort between chunks. They are not time estimates.

```mermaid
flowchart LR
  c1[1 Types and CRDs] --> c2[2 Rules library]
  c2 --> c3[3 Execution lifecycle]
  c1 --> c7[7 Webhook and routing]
  c3 --> c4[4 Access per run]
  c3 --> c5[5 Locks and restarts]
  c4 --> c6[6 Admission policies]
  c7 --> c8[8 Owner lookup]
  c5 --> c9[9 Packaging]
  c6 --> c9
  c8 --> c9
  c9 --> c10[10 End-to-end test]
```

### Order of work

- **One person:** follow the chunk numbers.
- **Two people:** after chunk 1, one takes the rules library and the controller (2 to 6), and the other takes the trigger service (7, 8).
- **Chunk 5 carries the most risk**, because mistakes only show up when requests overlap or the controller restarts. Its design is in section 4 of `contracts.md`.

### What `envtest` covers

`envtest` runs a real API server and etcd locally, but no nodes. It covers CRD validation, admission policies, RBAC, status changes, simultaneous requests and restarts.

It does not run Jobs or garbage collection. Tests in milestone 2 therefore set the Job's result themselves, and chunk 10 checks the rest in `kind`.

## Milestone 1: Types and rules

### 1. Types and CRDs (S)

**Scope**

- Public `bookrunner` repository with a protected `main` branch, one Go module, `cmd/` and `internal/`, licensed under the Apache License 2.0
- Go types for `Runbook` and `RunbookExecution`, with CRDs generated from them
- CI for linting, unit tests and generated files
- Lint rule that stops the trigger service and controller from importing each other
- `envtest` binaries for Kubernetes 1.30 or later available to the CI runners

**Done when**

- [ ] The generated CRDs contain every validation rule in `runbook-crds.yaml`
- [ ] CI fails if the generated files are out of date
- [ ] CI fails if one service imports the other

### 2. Rules library (M)

**Scope**

- Parameters: undeclared, missing, defaults, and matching the entire value against its pattern
- Target: filling in references such as `$(RB_NAMESPACE)`
- Allowed requesters and suspended runbooks
- Scope: namespaces, resources and namespace labels, where excludes always win
- Run limit and start deadline

These are plain functions with no Kubernetes calls. The current time is passed in, so tests never wait.

**Done when**

- [ ] Every rule returns its own rejection reason, and each reason has a test
- [ ] Edge cases are covered: exactly at the limit, exactly at the deadline, and both included and excluded
- [ ] The package does not import a Kubernetes client

## Milestone 2: Controller

### 3. Execution lifecycle (M)

**Scope**

- Move an execution from `Pending` through `Running` to a final phase
- Use the current Runbook until the Job is created, and record what was used in `status.resolved`
- Create the script ConfigMap and the Job, with parameters as environment variables and no retries
- Read the exit code and message: 0 is fixed, 10 is nothing to do, anything else is failed
- Handle timeouts and image pull failures
- Pass the mode to the script as `RB_DRY_RUN`. The controller treats both modes the same
- Set the `Ready` condition on Runbooks

**Done when**

- [ ] Each result leads to the correct phase and reason
- [ ] `RB_DRY_RUN` is `true` in `DryRun` and `false` in `Auto`
- [ ] If a runbook changes while an execution waits, the new version runs and is recorded
- [ ] Each cause of `Ready=False` is reported with its own reason
- [ ] An image pull failure is reported as such, and leaves `startedAt` empty

### 4. Access per run (M)

**Scope**

- Create a temporary service account with a unique name in the `runbooks` namespace
- Bind it to the runbook's ClusterRole in the target namespace only
- Confirm that the access is active before creating the Job
- Remove both when the Job ends, using a finalizer and a regular sweep for leftovers
- Give the controller the right to bind runbook roles, but not to create or change roles

**Done when**

- [ ] The temporary account is allowed in the target namespace and refused in another
- [ ] Two runs of the same runbook in different namespaces cannot reach each other's namespace
- [ ] Nothing is left behind after success, failure, timeout or deletion of the execution
- [ ] Stopping the controller at any step and starting it again still cleans up
- [ ] If access cannot be granted, the execution fails and no Job is created

### 5. Locks and restarts (L)

**Scope**

- Only one run at a time per target, across all runbooks, with a `Lease` as the lock
- Run limit per runbook and target, counting only runs that started
- Waiting requests that start later or expire
- Start and end sequences that can continue after a restart at any step

**Done when**

- [ ] Many simultaneous requests for one target never overlap, over repeated test runs
- [ ] An execution that holds the lock passes its own lock check
- [ ] A restart at any step never starts a second Job for the same execution
- [ ] A waiting request starts when the lock is released, or expires at its deadline
- [ ] Suspending a runbook stops requests that are already waiting
- [ ] A finished run is always visible to the next limit check

### 6. Admission policies (S)

**Scope**

- **Verified requester:** `requestedBy` must match the authenticated user
- **One namespace:** `Runbook` and `RunbookExecution` objects are allowed only in `runbooks`
- **Guarded controller:** it may bind only `rb-*` roles to temporary accounts, never in protected namespaces, and may delete only its own bindings

All use the built-in `ValidatingAdmissionPolicy`. Kyverno is not needed.

**Done when**

- [ ] An execution with a forged `requestedBy` is refused
- [ ] Both kinds are refused outside `runbooks`
- [ ] The controller's account cannot bind other roles, bind other accounts or bind in a protected namespace
- [ ] The controller's account cannot delete a binding it did not create
- [ ] Normal runs still work with both policies active

## Milestone 3: Trigger service

### 7. Webhook and routing (M)

**Scope**

- Alertmanager webhook, protected by a bearer token
- Small `Source` interface, with Alertmanager as the only source
- Route configuration: match labels, choose a runbook and map its parameters. The first match wins
- Execution names derived from the runbook, alert fingerprint and start time
- Alerts older than the configured maximum age are ignored

The responses are defined in section 9 of `contracts.md`.

**Done when**

- [ ] Sending the same alert twice creates one execution
- [ ] A notification with several alerts is handled correctly, even if one of them fails
- [ ] Every response in `contracts.md` has a test
- [ ] Requests without valid credentials are refused
- [ ] Alerts from Bookrunner itself never start a runbook
- [ ] An invalid route file stops the service at startup, and is ignored with a clear error when it changes later

### 8. Owner lookup (S)

**Scope**

- Find the workload that owns the pod named in an alert, for example pod to ReplicaSet to Deployment
- Make the owner's kind and name available to routes and parameters

**Done when**

- [ ] Pods owned by a Deployment, StatefulSet, DaemonSet, Job or CronJob resolve correctly
- [ ] A pod that no longer exists or has no owner does not match routes that need an owner

## Milestone 4: First release

### 9. Packaging (M)

**Scope**

- One container image per service, plus the `runbook-tools` base image for scripts
- Images on `ghcr.io`, made public together with the repository
- Helm charts, with the CRDs separate from the services
- Neutral defaults: registry and protected namespaces are Helm values, with nothing specific to one company. Routes are not part of the chart
- RBAC, admission policies and NetworkPolicy
- Metrics, alerts and audit log fields as named in section 15 of `contracts.md`
- Structured audit log for every phase change
- Deletion of old executions, after 168 hours by default

**Done when**

- [ ] The charts pass linting and schema validation in CI
- [ ] Once published, the images can be pulled without logging in
- [ ] Each service account has only the permissions it uses
- [ ] Every phase change produces one audit log entry with the requester and correlation ID
- [ ] Old executions are deleted, and a limit window longer than the retention is reported on the Runbook

### 10. End-to-end test (M)

**Scope**

- Install the charts in `kind`
- Run everything in `sample-runbooks.yaml` and `sample-executions.yaml`
- Send a test alert that starts a sample
- Check what `envtest` cannot

**Done when**

- [ ] Every sample execution ends with its documented result
- [ ] The test alert leads to one `Succeeded` execution
- [ ] `sample-list-pods` can list pods in its target namespace, and is refused in another
- [ ] A wrong image name ends as an image pull failure
- [ ] Deleting an execution also deletes its Job and ConfigMap
- [ ] The test runs in CI

## After development: rollout

1. Install in a test cluster and run the samples with `kubectl`.
2. Add the trigger service and start a sample with a test alert.
3. Add the first real runbook, first in `DryRun`, then in `Auto`.
4. Install in production with that runbook in `DryRun`. Compare its output with what on-call engineers did.
5. Switch to `Auto` in production, one runbook at a time, starting with low-risk actions.

Tell the security team before step 1, because automatic RoleBindings may raise alerts.

## Not in the first release

- Runbooks that fix real problems. Only samples are included
- Approval step
- Separate cooldown. A run limit covers it
- Automatic retries
- Trigger sources other than Alertmanager
- Runbooks for nodes and other cluster-scoped objects
- Runbooks that need a fixed identity, such as Azure workload identity
- Several policies for one runbook in the same cluster
- The optional web UI is specified in `features/f8-web-ui.md`

## Open decisions

| Decision | Needed before |
|---|---|
| Which real alert to fix first | Step 3 of the rollout |
| Additional protected namespaces, and who maintains the list | Production |
| Log store and retention for audit logs | Production |
