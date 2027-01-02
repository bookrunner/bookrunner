# Bookrunner: MVP contracts

This file answers the design review and settles the behaviour that code depends on. If it disagrees with the design document or the development plan, this file wins. The CRD schema is in `runbook-crds.yaml`.

| File | Use |
|---|---|
| `contracts.md` | Binding behaviour. Wins over every other file |
| `contracts-grok.md` | Accepted defaults for gaps found in the fourth review. Used only where `contracts.md` is silent |
| `runbook-crds.yaml` | Binding schema |
| `development-plan.md` | Order of work and acceptance criteria |
| `design.md` | Background and reasons. It matches this version, so it can be read, but it defines nothing (R3) |
| `sample-runbooks.yaml`, `sample-executions.yaml` | Samples for development and tests. They assume a `kind` cluster, where the user is `kubernetes-admin`, and a running controller |

The repository is public and licensed under the Apache License 2.0 (R6).

IDs such as (Q9) refer to the first review, and (R1) to the second. "Must" is a requirement that needs a test.

## 1. Names and sources of truth

| Item | Value |
|---|---|
| API group and version (Q1) | `bookrunner.github.io/v1alpha1` |
| Go module (Q1) | `github.com/bookrunner/bookrunner` |
| Namespace for runbooks, executions and Jobs | `runbooks` |
| Namespace for the controller and trigger service | `bookrunner-system` |

- **CRD source of truth (Q1):** `runbook-crds.yaml` until chunk 1 is finished. After that, the Go types generate the CRDs. Chunk 1 is done when the generated files contain every rule in `runbook-crds.yaml`.
- **Namespace (Q26, R8):** both resources are used only in `runbooks`. An admission policy refuses both kinds anywhere else, because the controller would ignore them.
- **Web UI (Q17):** there is an optional read-only UI, see section 17.

## 2. Parameters and target

**Parameters**

- An execution's `params` may contain only declared names. Anything else is rejected.
- A pattern is RE2 and must match the entire value, as if wrapped in `^(?:...)$`.
- Defaults are checked against the pattern too.

**Target substitution (Q9)**

- Syntax: `$(RB_NAME)`. It may appear in `target.namespace`, `target.kind` and `target.name`, more than once and mixed with other text. It works nowhere else.
- A placeholder for an undeclared parameter makes the Runbook `Ready=False`.
- A placeholder whose parameter has no value makes the execution `Rejected` with `InvalidParams`.
- After substitution, the namespace must be a valid namespace name, the name a valid object name, and the kind must match `^[A-Z][A-Za-z0-9]*$`. Otherwise the result is `InvalidParams`.

The Runbook, including `target`, is therefore the same in every cluster. Only `policy` is patched.

**Durations and limits**

- There is no separate cooldown (Q5). `limit: { count: 1, window: 30m }` has the same effect.
- `limit` defaults to 3 runs in 24 hours. A runbook is never unlimited (Q6).

## 3. Execution lifecycle

### No snapshot and no approval (Q16, Q47)

A Job starts as soon as every rule passes. There is no approval step and no "accepted" state.

While an execution is `Pending`, the controller always uses the current Runbook. What it reads in step 4 of the start sequence is what runs, and it is recorded in `status.resolved`. A corrected, suspended or restricted runbook therefore also affects executions that are still waiting.

### Evaluation order

One pure function evaluates an execution and returns the first rule that does not pass. Its order is fixed, so reasons are predictable.

| # | Check | Result if it fails |
|---|---|---|
| 1 | The Runbook exists (Q28) | Rejected, `RunbookNotFound`, immediately |
| 2 | The start deadline has not passed | Expired, `StartDeadlinePassed` |
| 2b | The execution is not tracked, or has no valid `alert-resolved-at` | Expired, `AlertResolved` |
| 3a | The controller has processed the Runbook's current generation **and its latest resume request** | Stays Pending, `WaitingForRunbook` |
| 3b | The Runbook is `Ready` | Rejected, `RunbookNotReady` |
| 4a | The Runbook is not suspended (Q46) | Rejected, `Suspended` |
| 4b | The Runbook is not paused | Rejected, `RunbookPaused` |
| 5 | The requester is allowed | Rejected, `RequesterNotAllowed` |
| 6 | Parameters and target are valid | Rejected, `InvalidParams` |
| 7 | The target namespace exists, is in scope and is not protected (R5) | Rejected, `OutOfScope` |
| 8 | The limit for this target is not reached | Rejected, `LimitReached` |
| 9 | The total limit is not reached | Rejected, `TotalLimitReached` |
| 10 | There is capacity for another run | Pending, `WaitingForCapacity` |
| 11 | The lock is free, or already held by this execution (R1) | Stays Pending, `WaitingForLock` |

- **Rule 3a** passes when the `Ready` condition exists and its `observedGeneration` equals the Runbook's `metadata.generation`, and the annotation `bookrunner.github.io/resume-request` is empty or equal to `status.lastResumeRequest`.
- **Rule 4b** fails if `Paused` is `True`, or if the pause function says that the runbook must be paused.
- **Rule 7** always reads the Namespace object, even if the scope is `["*"]`. A missing namespace is rejected, not retried.
- **Rule 11** passes for the holder, which is the execution whose UID is the Lease's `holderIdentity`. Otherwise the check after taking the lock would always fail.
- If neither capacity nor the lock is available, the reason is `WaitingForCapacity`.
- API errors are never a rejection. The controller tries again until the deadline.
- Changes to a Runbook must trigger a new evaluation of its Pending executions.

**Start deadline (Q22):** `metadata.creationTimestamp` plus `startWithin`, or `startBefore` if that is earlier. The alert's `startsAt` plays no part.

### Phases and reasons (Q23)

| Phase | Reasons |
|---|---|
| Pending | `WaitingForRunbook`, `WaitingForCapacity`, `WaitingForLock`, `PreparingAccess`, `Starting` |
| Running | `JobCreated` |
| Succeeded | `Completed` |
| Skipped | `NothingToDo` |
| Failed | `ScriptFailed`, `Timeout`, `ImagePullFailed`, `PodNotStarted`, `AccessSetupFailed`, `JobCreationFailed`, `JobMissing` |
| Rejected | `RunbookNotFound`, `RunbookNotReady`, `Suspended`, `RunbookPaused`, `RequesterNotAllowed`, `InvalidParams`, `OutOfScope`, `LimitReached`, `TotalLimitReached` |
| Expired | `StartDeadlinePassed`, `AlertResolved` |

**Pending reasons (R4)**

| Reason | Written when |
|---|---|
| `WaitingForRunbook` | Rule 3a does not pass |
| `WaitingForCapacity` | Rule 10 does not pass |
| `WaitingForLock` | Rule 11 does not pass |
| `PreparingAccess` | All rules pass, before the temporary objects are created (step 5) |
| `Starting` | Together with `jobName`, before the Job is created (step 7) |

The phase is empty until the controller first evaluates the execution.

A final phase never changes. `Timeout` means the script had started. `PodNotStarted` means it had not, for a cause other than the image.

### What is recorded (Q14, Q15)

`status.resolved` holds the Runbook generation, mode, target, parameters including defaults, image reference, image ID, ClusterRole, timeout, script hash and `resolveWithin`. `params` is left out if the runbook has none, so it stays optional in the CRD (R10). The requester is already in `spec.trigger`.

An execution is tracked if its source is `alertmanager` and it has a valid `bookrunner.github.io/alert-starts-at`. Only tracked executions can be cancelled by rule 2b or receive `status.outcome`. `status.outcome` is written once, after the end sequence, and never changes the phase. The result is `Resolved`, `NotResolved` or `AlreadyResolved`. `alert-resolved-at` is cut to whole seconds before the comparison. The same second as `startedAt` is `AlreadyResolved`. The end of `resolveWithin` is included. If the annotation is missing, the controller waits until `finishedAt` + `resolveWithin` + 10 minutes, then writes `NotResolved`. After a restart it still checks the recorded times first.

The full script is not copied into the status. It is in the execution's immutable ConfigMap, which exists as long as the execution does. After that, the audit log has the hash and Git has the text.

`status.notifications` records, by receiver, whether `finished` and `outcome` were `Sent` or `Dropped`.

### Run limit (Q44, Q45)

- The limit applies per Runbook and resolved target.
- Every execution with `startedAt` set counts, whatever its result or mode. That includes exit code 10, failures and dry runs. This is intended: a dry run then shows how often `Auto` would really run.
- It counts executions whose `startedAt` lies within the window, looking back from now.
- **A busy target or missing capacity makes an execution wait. A reached limit rejects it.**

| | `limit` | `totalLimit` |
|---|---|---|
| Applies to | One runbook and one target | One runbook, all targets |
| Counts started runs within the window | Yes | Yes |
| Counts active runs that have not started | No. The lock allows only one per target | Yes. Otherwise many could pass before the first one starts |
| Counts dry runs, manual runs, exit code 10 and failures | Yes | Yes |
| Counts runs that never started and have ended | No | No |

There is no cooldown in the MVP. It would do nearly the same as the limit, and it would reject useful runs: if three pods of one Deployment fail together, three executions target the same Deployment, and each should get its turn.

### DryRun (Q29, Q30)

`DryRun` is a feature of the script, not of the controller. The controller treats both modes the same: same checks, lock, access, Job, limit and result. The only difference is one environment variable.

| `policy.mode` | `RB_DRY_RUN` | The script must |
|---|---|---|
| `DryRun` | `true` | Check the problem, print what it would do, and change nothing |
| `Auto` | `false` | Do its work |

- `status.resolved.mode` records the mode, and `kubectl get rbx` shows it. A successful dry run is `Succeeded`, like any other run.
- **The controller cannot enforce that a dry run changes nothing (R12).** The script has its normal permissions, in production too. For the MVP, reviewing each script is the control. A separate read-only role for dry runs can be added later without breaking anything.
- As a safety net, the CRD refuses `mode: DryRun` if the script does not mention `RB_DRY_RUN` at all. Because `DryRun` is the default, the author of a script without support must choose `Auto` explicitly.

## 4. Locking and restarts

This section is the design required before chunk 5. It is accepted when the maintainer merges it (Q94).

### Lock (Q42, Q48)

The lock is a Kubernetes `Lease` in `runbooks`. Creating an object with a fixed name succeeds only once, so the API server decides who holds the lock. It stays correct with an outdated cache, parallel workers or two controllers that briefly both believe they are the leader.

- **Key:** resolved namespace, kind and name, across all runbooks.
- **Lease name:** `rbx-lock-` plus the first 40 hex characters of `sha256("<namespace>/<kind>/<name>")`.
- **Holder:** `spec.holderIdentity` is the execution's UID. An annotation holds its name.
- **No expiry by time.** A lock is taken over only if its holder no longer exists, or is in a final phase with its Job gone. Takeover deletes the Lease with its UID and resource version as preconditions, then creates a new one.

Runbooks lock each other only if they use the same target. Runbooks for one workload should all target the workload, not its pods.

**Order (Q43):** not guaranteed. When a lock is released, any waiting execution may take it. The others wait until their start deadline.

### Replicas (Q49)

Two replicas with leader election by default. Leader election avoids duplicate work. The Lease per target and the rules below provide the safety.

### Start sequence

All reads in this sequence go directly to the API server, not to the cache.

1. Evaluate rules 1 to 10. Most rejections end here, without a lock. An execution that is rejected or waits for capacity never takes the lock.
2. Add the finalizer.
3. Take the lock. Release any other lock this execution still holds.
4. Evaluate all rules with the current Runbook and existing executions. If the resolved target is not the one that was locked, release everything and start again.
5. Set reason `PreparingAccess`. Create the service account, the RoleBinding and the ConfigMap with the script. If `clusterRoleName` or the target namespace has changed, replace the RoleBinding.

**An execution that is not active holds nothing.** If a rule fails in step 1, 3 or 4, the controller first removes the RoleBinding, the service account, the script ConfigMap, every lock this execution holds, and the annotation `bookrunner.github.io/access-started-at`. Only then does it write the new status.

The controller holds one lock inside its process from the direct list of executions in step 4 until `PreparingAccess` is written. The ClusterRole check happens inside that lock.

During `PreparingAccess` the controller evaluates the rules again every second, in this order:

1. Rules 1, 2 and 2b. If one fails, the run ends and everything is released.
2. Rule 3a. If it fails, the execution stays in `PreparingAccess` and is evaluated again after 1 second. Nothing is created, removed or written, and it still uses capacity.
3. Does it still hold the lock for the target that the current Runbook gives? If not, everything is released, and it is evaluated in the same round like a new execution, with all rules. If the target cannot be worked out, rule 6 rejects it.
4. Rules 3b to 7. If one fails, the run is rejected and everything is released.
5. Rules 8 to 11 pass. The execution met the limits when it entered `PreparingAccess`, and it holds the lock.
6. Wait until the access is active.
7. Write `status.resolved`, `status.jobName` and reason `Starting`.
8. Create the Job.
9. Set the phase to `Running`. Set `startedAt` once the container has started.

If the execution is rejected or expires after step 3, the end sequence removes what was created.

### End sequence

1. As soon as the Job has finished, delete the RoleBinding, then the service account.
2. Wait until none of the Job's pods is still running.
3. Write the final phase, `exitCode`, `message` and `finishedAt`.
4. Delete the Lease.
5. Remove the finalizer.

If a pod cannot be confirmed as stopped, for example because its node is unreachable, the lock stays in place and a metric raises an alert. Starting a second run would not be safe.

The result is written before the lock is released. The next execution therefore always sees it when it checks the limit.

Deleting an execution during a run deletes its Job, waits for the pod to stop, and then removes the access and the lock.

### Restarts (Q50)

Every step can be repeated, and restarting continues from what exists:

| Found after a restart | Action |
|---|---|
| Pending, `jobName` not set | Start sequence again. Existing objects are reused, or replaced if they no longer match |
| Pending, `jobName` set, Job exists | Continue with step 9 |
| `jobName` set, reason `Starting`, Job missing, within 60 seconds | Create the Job again with the same name |
| `jobName` set, Job missing after that | Failed, `JobMissing`. **The Job is never created again** |
| Final phase, finalizer still present | Continue the end sequence |

`jobName` is written before the Job is created. A crash between the two causes a failed execution that never ran, which a person looks at. The alternative could run a script twice.

The controller decides on `JobMissing` only after the Job has been missing for 60 seconds. This gives a former leader, which may still be between steps 7 and 8, time to stop.

API errors are never a rejection. A failed ClusterRole read is retried. If creating the Job fails with a timeout or dropped connection, the controller retries Create with the same name while the execution is still `Starting` and inside that 60 second grace. `JobCreationFailed` is used only when the API server refuses the Job as invalid or forbidden.

A sweep every 10 minutes deletes temporary objects whose execution no longer exists. It lists those objects first and the executions afterwards, so a run that starts during the sweep keeps its objects.

If an execution is rejected or expires after the lock or temporary access exists, including during `PreparingAccess`, the controller removes the RoleBinding, ServiceAccount and Lease before it drops the finalizer.

## 5. Access and Job

### Temporary objects (Q37)

The service account, RoleBinding, ConfigMap and Job of an execution all have the same name: `rbx-<execution UID>`. It is unique even if an execution's name is used again.

| Label | Value |
|---|---|
| `app.kubernetes.io/managed-by` | `bookrunner` |
| `bookrunner.github.io/execution` | Execution name |
| `bookrunner.github.io/runbook` | Runbook name |

Objects in `runbooks` have an owner reference to the execution. The RoleBinding cannot have one, because it is in another namespace.

### Checking access (Q38)

The controller reads the ClusterRole and sends one `SubjectAccessReview` per combination of API group, resource and verb, for the temporary account in the target namespace. If a rule lists `resourceNames`, the check uses each of those names. All must be allowed. It repeats this every second for up to 30 seconds, then fails with `AccessSetupFailed`.

With several API servers, one of them can still be slightly behind. The first `kubectl` call of a script can then fail, which ends the run as `ScriptFailed`. This is accepted for the MVP.

### Roles a runbook may use (Q74)

The controller refuses a ClusterRole that contains any of these, by setting the Runbook to `Ready=False`:

- wildcards in API groups, resources or verbs
- access to Secrets
- `bind`, `escalate` or `impersonate`
- changes to Roles, RoleBindings or service accounts, including tokens

It checks this again in step 4 of the start sequence. CI in the `runbooks` repository runs the same check.

This is not complete protection. A role that can create pods or Jobs can still mount any Secret in that namespace, so reviewers must treat it like access to Secrets.

### Right to bind

The controller's own ClusterRole uses an aggregation rule. Each runbook ships a small second ClusterRole, labelled `bookrunner.github.io/aggregate-to-controller: "true"`, that grants `bind` on its own role by name. With Argo CD, set `resource.compareoptions.ignoreAggregatedRoles: true`, or the filled-in rules show up as drift. `envtest` does not run aggregation, so tests set the rules directly.

The controller may create Jobs, ServiceAccounts and ConfigMaps only in `runbooks`. Pods there are read-only. Those rights live in a Role in `runbooks`. The ClusterRole keeps only cluster-wide needs: Namespaces, ClusterRoles, RoleBindings in target namespaces, and SubjectAccessReviews. The manager cache watches namespaced objects only in `runbooks`.

### Job (Q31)

| Setting | Value |
|---|---|
| `backoffLimit` | 0 |
| `completions`, `parallelism` | 1 |
| `restartPolicy` | `Never` |
| `activeDeadlineSeconds` | `job.timeout`. Includes the time to pull the image |
| `ttlSecondsAfterFinished` | Not set. The Job is deleted with its execution |
| `terminationMessagePolicy` | `FallbackToLogsOnError` |
| Pod security | Non-root, no privilege escalation, all capabilities dropped, `RuntimeDefault` seccomp, read-only root filesystem |
| User ID | Not set, so that OpenShift can assign one |
| Writable paths | `emptyDir` at `/tmp` |
| Resources | Controller settings. Default: requests 50m CPU and 64Mi, memory limit 256Mi |

The controller records an image pull error while the pod is still visible, because Kubernetes deletes the pod when the deadline passes.

If the Job fails for another reason, including `BackoffLimitExceeded` after a pod is evicted or deleted, the execution ends. `DeadlineExceeded` still wins when it is present. Otherwise a run that had started is `Failed` with `ScriptFailed`, and a run that had not started is `Failed` with `PodNotStarted`, or `ImagePullFailed` if an image pull error was seen. The lock and temporary access are removed as for any other finished run.

### Script (Q33)

The ConfigMap has one key, `script.sh`, is marked `immutable`, and is mounted at `/runbook`. The container runs `bash /runbook/script.sh`. The script sets its own shell options, and CI requires `set -euo pipefail`.

### Environment (Q32)

- every declared parameter that has a value
- `RB_EXECUTION_NAME`, `RB_CORRELATION_ID` and `RB_DRY_RUN`
- `HOME=/tmp`

Target fields are not added separately, because they come from parameters. The controller must write `$` as `$$` in values. Otherwise Kubernetes expands text such as `$(HOME)`.

### Network (Q77)

A NetworkPolicy blocks all incoming traffic to Job pods. Outgoing traffic is open by default, because scripts need the API server and sometimes Prometheus. A Helm value can restrict it to given address ranges.

## 6. Runbook status (Q27)

The controller reconciles Runbooks in chunk 3 and sets the `Ready` condition. `Ready=False` has one of these reasons:

| Reason | Cause |
|---|---|
| `InvalidPattern` | A pattern does not compile, or a default does not match it |
| `UnknownPlaceholder` | The target uses an undeclared parameter |
| `ClusterRoleNotFound` | The ClusterRole does not exist |
| `ClusterRoleNotAllowed` | See "Roles a runbook may use" |
| `RetentionTooShort` | The `limit` or `totalLimit` window, or `resolveWithin` + 10 minutes, is longer than the retention |

The controller also sets the `Paused` condition. `Paused=True` has reason `ConsecutiveFailures`. `Paused=False` has reason `NotPaused`, `SpecChanged` or `Resumed`.

`status.notifications` records, by receiver, the last `paused` and `resumed` events, each with the condition time and `Sent` or `Dropped`.

## 7. Retention (Q84)

The controller deletes executions in a final phase once `finishedAt` is older than its retention setting. The default is 168 hours. Because a longer limit window makes the Runbook `Ready=False`, retention never deletes an execution that is still needed.

## 8. Manual runs (Q20)

People may create executions with `kubectl`, if RBAC lets them create the object and their user name is in `allowedRequesters`.

- `source` is `manual`, and `requestedBy` is their own user name, as shown by `kubectl auth whoami`.
- The name is free, up to 63 characters. `correlationId` is optional, for example a ticket number.

## 9. Trigger service

### Route configuration (Q54, Q55, Q56)

Routes live only in the `runbooks` repository (R2). Argo CD deploys them as the ConfigMap `bookrunner-routes` in `bookrunner-system`, which is mounted as a file. The Helm chart does not contain routes. Without the ConfigMap, the trigger service does not start. The service reloads the file when it changes. An invalid file stops the service at startup. Later, it keeps the last valid version and reports the error through a metric.

```yaml
version: v1alpha1
maxAlertAge: 1h
routes:
  - name: sample-with-owner-lookup
    source: alertmanager
    match:                          # all must be equal
      alertname: BookrunnerPodTest
      owner.kind: Deployment
    runbook: sample-sleep
    params:
      RB_NAMESPACE: { from: namespace }
      RB_NAME: { from: owner.name }
      RB_SECONDS: { value: "10" }
  - name: sample
    source: alertmanager
    match:
      alertname: BookrunnerTest
    runbook: sample-success
    params:
      RB_NAMESPACE: { from: namespace }
```

- The first matching route wins. Matching is by exact equality only.
- A route must set at least one `match` key. An empty or missing `match` is an error, because it would accept every alert.
- `from` accepts any alert label, plus `owner.kind` and `owner.name`. Annotations are not allowed, because they are free text.
- Unknown fields and duplicate route names are errors.
- If a `from` value is missing or empty, no execution is created. This is logged and counted.

The service does not read Runbook objects (Q57). The controller checks parameters, and CI checks that every route names an existing runbook.

### Owner lookup (Q66, Q67, Q69)

- The lookup happens only if a route needs `owner.*` and its other labels already match. An alert that names its Deployment does not need one.
- It uses the alert labels `namespace` and `pod`.
- It follows controller owner references: pod to ReplicaSet to its owner, and pod to Job to CronJob. The last owner found is the result.
- For a Job created by a CronJob, that is the CronJob. For any other Job, it is the Job.
- A pod without an owner, or one that no longer exists, has no `owner.*` values. Routes that need them do not match. Later routes that use only labels still can.
- An alert with no `namespace` or `pod` label is treated the same way: there is no owner, the route does not match, and the webhook does not return 503.

### HTTP responses (Q58, Q59, Q60)

| Situation | Response |
|---|---|
| Execution created, or it already exists | 200 |
| Alert with `status: resolved` | 200. Matching executions get `alert-resolved-at`. Missing or invalid `fingerprint`, or missing `endsAt`, is `missing_value`. `maxAlertAge` and routes do not apply |
| Alert with the label `bookrunner_internal: "true"` | 200, ignored |
| Alert older than `maxAlertAge` | 200, counted |
| No matching route, or a missing value | 200, counted and logged |
| Object refused as invalid or forbidden | 200, counted in a metric that raises an alert |
| Body is not valid Alertmanager JSON | 400 |
| Missing or wrong credentials | 401 |
| API server unavailable, throttling or timed out, for at least one alert | 503 for the whole request |

All alerts in a request are processed before the response is sent. A 503 makes Alertmanager send all of them again, which is safe because names are deterministic.

### Execution name (Q61)

```text
<runbook>-<hash>

runbook = runbook name, "." replaced by "-", cut to 50 characters, trailing "-" removed
hash    = first 12 hex characters of
          sha256(runbook name + "\n" + alert fingerprint + "\n" + startsAt in UTC, RFC 3339 with nanoseconds)
```

`correlationId` is the alert's fingerprint.

### Routing explain

`POST /explain/alertmanager` accepts the same Alertmanager JSON and bearer token as the webhook. It uses the same route matching, owner lookup and parameter fill, and it creates no execution.

The response is JSON with one entry per alert: `result`, `route`, `runbook`, `params`, `owner`, `executionName`, `wouldCreate` and `executionExists`. `result` is `matched` when the webhook would create or reuse an execution. Other values match the webhook counters: `resolved`, `internal`, `too_old`, `no_route` and `missing_value`. A missing parameter also names `missingParam` and `missingField`.

Explain does not check Runbook `Ready`, suspend, pausing, `allowedRequesters`, scope, lock, limit, total limit or capacity. Those remain controller decisions after an execution exists. Explain does not increment `bookrunner_trigger_alerts_total`. Resolved alerts are reported as `resolved` and change nothing. Invalid JSON is 400, a missing or wrong token is 401, and an API error during owner lookup or the existence check is 503.

### Authentication (Q63)

Bearer token, read from a mounted Secret and compared in constant time. Two tokens are accepted at once, so that they can be rotated. The chart supports TLS, which should be on, because the token is otherwise readable on the network. Mutual TLS can follow later.

## 10. Protected namespaces (Q53, Q72)

Runbooks can never target these namespaces. The list is a Helm value, used by both the admission policy and the controller:

`kube-*`, `openshift`, `openshift-*`, `argocd`, `runbooks`, `bookrunner-system`

Each user adds their own platform namespaces, for example for monitoring, certificates and secrets.

**Matching (R7):** an entry is either an exact name or a prefix that ends in `*`. No other patterns are allowed. The chart splits the list and writes it into the admission policy, which refuses a RoleBinding created by the controller unless this is true:

```text
!(request.namespace in ['openshift', 'argocd', 'runbooks', 'bookrunner-system']) &&
!(['kube-', 'openshift-'].exists(p, request.namespace.startsWith(p)))
```

## 11. Suspending a runbook in an emergency (Q91)

```bash
kubectl -n runbooks patch runbook sample-success --type merge -p '{"spec":{"suspended":true}}'
```

`suspended` must be left out of Git for active runbooks. With its default comparison, Argo CD normally ignores fields that Git does not define, so self-heal should leave this change alone. This depends on the diff strategy and sync options, so it must be tested with the ones in use. To make it permanent, set it in Git afterwards.

To suspend everything:

```bash
kubectl -n runbooks get runbooks -o name | xargs -I{} \
  kubectl -n runbooks patch {} --type merge -p '{"spec":{"suspended":true}}'
```

Suspending does not stop a Job that is already running. Deleting its execution does.

To resume a paused runbook, change its spec or annotate it:

```bash
kubectl -n runbooks annotate runbook sample-failure --overwrite \
  bookrunner.github.io/resume-request="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

The annotation value is only compared with `status.lastResumeRequest`. The controller does not change `spec.suspended` or the annotation.

## 12. Sample runbooks and script image (Q81, Q87, Q99)

Development uses only the runbooks in `sample-runbooks.yaml`. They print, sleep or list pods, and change nothing. `sample-executions.yaml` starts them and states the expected result of each.

| Runbook | Result | Used to test |
|---|---|---|
| `sample-success` | `Succeeded` | The normal case and `DryRun` |
| `sample-failure` | `Failed`, exit code 1 | Failures and their alert |
| `sample-nothing-to-do` | `Skipped`, exit code 10 | The special exit code |
| `sample-sleep` | `Succeeded`, or `Failed` with `Timeout` | Locks, restarts and timeouts |
| `sample-list-pods` | `Succeeded` | Access from inside the pod |

A runbook that fixes a real problem is not part of the first release.

**`runbook-tools`** contains bash, coreutils, `kubectl`, `jq`, `curl` and CA certificates. It sets a numeric non-root user, because Kubernetes cannot otherwise confirm that the container does not run as root. It must also work with any other user ID, for OpenShift, and is built for amd64 and arm64.

**Image references (R9):** the samples use the tag `:dev`, which is allowed only in development. Real runbooks pin the image by digest. CI in the `runbooks` repository checks this; the CRD does not.

## 13. Development and rollout

**Chunk 3 (Q92)** calls the rules library from chunk 2 from the start, so it needs chunk 2. Until chunks 4 to 6 are finished, the controller runs only in tests and is not released.

**Rollout (Q98)**

1. Install in a test cluster and run the samples with `kubectl`.
2. Add the trigger service and start a sample with a test alert.
3. Add the first real runbook, first in `DryRun`, then in `Auto`.
4. Install in production with that runbook in `DryRun`. Compare its output with what on-call engineers did.
5. Switch to `Auto` in production, one runbook at a time.

## 14. Remaining decisions

Nothing here blocks development.

- **Kubernetes version (Q90):** confirmed. All clusters run Kubernetes 1.30 or OpenShift 4.17 or later.
- **First real alert and its fix (Q99):** needed for step 3 of the rollout.
- **Protected namespaces (Q72):** each user extends the default list before production.
- **Log store and retention for audit logs:** needed before production.

## 15. Names used in code (R11)

**Kubernetes objects**

| Item | Name |
|---|---|
| Finalizer on executions | `bookrunner.github.io/cleanup` |
| Leader election Lease, in `bookrunner-system` | `bookrunner-controller` |
| Service accounts, in `bookrunner-system` | `bookrunner-controller`, `bookrunner-trigger`, `bookrunner-ui` |
| UI Service, in `bookrunner-system` | `bookrunner-ui`, ClusterIP, port 8080 |
| Annotation on the lock with the holder's name | `bookrunner.github.io/execution` |
| Resume request annotation | `bookrunner.github.io/resume-request` |
| Access setup annotation | `bookrunner.github.io/access-started-at` |
| Alert fingerprint label | `bookrunner.github.io/alert-fingerprint` |
| Alert start annotation | `bookrunner.github.io/alert-starts-at` |
| Alert resolved annotation | `bookrunner.github.io/alert-resolved-at` |
| Trigger admission policy | `bookrunner-guarded-trigger` |
| Routes ConfigMap and key | `bookrunner-routes`, `routes.yaml` |
| Webhook token Secret and keys | `bookrunner-webhook-token`, `token` and optionally `token-previous` |
| Notifications ConfigMap and keys | `bookrunner-notifications`, `notifications.yaml` and optionally `ca.crt` |
| Notification Secret keys | `bookrunner-notification-secrets`, `<receiver>`, `<receiver>.token`, `<receiver>.hmac` |
| Notification mounts | `/etc/bookrunner/notifications`, `/etc/bookrunner/notification-secrets` |
| Notification headers | `X-Bookrunner-Event`, `X-Bookrunner-Id`, `X-Bookrunner-Signature` |

**Ports and paths**

| Item | Value |
|---|---|
| Alertmanager webhook | `POST /webhook/alertmanager`, port 8080, with or without TLS |
| Routing explain | `POST /explain/alertmanager`, port 8080, same bearer token as the webhook |
| Health checks | `/healthz` and `/readyz`, port 8081. The chart probes both on the controller, the trigger and the UI |
| Web UI | Pages on port 8080: `/`, `/executions`, `/executions/<name>`, `/runbooks`, `/runbooks/<name>`, `/static/ui.css`, `/static/ui.js` |
| Metrics | `/metrics`, port 9090 |
| Request body | At most 1 MiB. A larger webhook or explain request is refused with HTTP 413 |

**Metrics**

| Metric | Type | Labels |
|---|---|---|
| `bookrunner_executions_total` | Counter, on reaching a final phase | `runbook`, `phase`, `reason`, `mode`, `source` |
| `bookrunner_execution_duration_seconds` | Histogram, from `startedAt` to `finishedAt`. Buckets run from 1 second to 24 hours | `runbook`, `mode` |
| `bookrunner_execution_last_failure_timestamp_seconds` | Gauge | `runbook` |
| `bookrunner_cleanup_blocked` | Gauge, number of runs whose pod cannot be confirmed as stopped | none |
| `bookrunner_executions_active` | Gauge, executions that use capacity | `runbook` |
| `bookrunner_executions_waiting` | Gauge, Pending executions that are not active | `reason` |
| `bookrunner_runbook_paused` | Gauge, 0 or 1 | `runbook` |
| `bookrunner_execution_outcomes_total` | Counter, when `status.outcome` is first written | `runbook`, `mode`, `result` |
| `bookrunner_trigger_alerts_total` | Counter | `source`, `route`, `result` |
| `bookrunner_trigger_routes_valid` | Gauge, 1 or 0 for the latest route file | none |
| `bookrunner_notifications_total` | Counter. `sent` and `dropped` count events, `failed` counts attempts | `receiver`, `event`, `result` |
| `bookrunner_notifications_oldest_pending_seconds` | Gauge, age of the oldest due event, or 0 | `receiver` |
| `bookrunner_notifications_config_valid` | Gauge, 1 or 0. Not reported if there is no configuration | none |

- `result` is one of `created`, `exists`, `resolved`, `internal`, `too_old`, `no_route`, `missing_value`, `refused` or `error`.
- If a Runbook does not exist, its label value is empty. Execution, correlation and trace IDs are never labels.

**Alerts**

| Alert | Condition |
|---|---|
| `BookrunnerExecutionFailed` | `time() - bookrunner_execution_last_failure_timestamp_seconds < 900` |
| `BookrunnerCleanupBlocked` | `bookrunner_cleanup_blocked > 0` for 10 minutes |
| `BookrunnerRoutesInvalid` | `bookrunner_trigger_routes_valid == 0` for 5 minutes |
| `BookrunnerExecutionRefused` | `increase(bookrunner_trigger_alerts_total{result="refused"}[15m]) > 0` |
| `BookrunnerRunbookPaused` | `max by (runbook) (bookrunner_runbook_paused) == 1` |
| `BookrunnerStormRejected` | `sum by (runbook) (increase(bookrunner_executions_total{reason="TotalLimitReached"}[15m])) > 0` |
| `BookrunnerNotificationsDelayed` | `max by (receiver) (bookrunner_notifications_oldest_pending_seconds) > 600` for 5 minutes |
| `BookrunnerNotificationsDropped` | `sum by (receiver) (increase(bookrunner_notifications_total{result="dropped"}[15m])) > 0` |
| `BookrunnerNotificationsInvalid` | `bookrunner_notifications_config_valid == 0` for 5 minutes |

- The failure alert uses a timestamp because `increase()` misses the first failure of a new series.
- To catch the first refusal, the trigger service sets the `refused` counter of each route to 0 when it loads the routes.
- All of these alerts carry the label `bookrunner_internal: "true"`. The trigger service ignores such alerts, so Bookrunner can never start a runbook because of its own failure.
- When the Prometheus Operator CRDs are present, the chart installs a `PrometheusRule` and `ServiceMonitor`s for the controller and trigger. kube-prometheus-stack needs matching labels in `prometheus.labels`. Without those CRDs, the same rules stay in ConfigMap `bookrunner-alerts`.

**Audit log**

One JSON line on standard output for every phase change, with these fields: `audit` (always `true`), `event` (`phase`, `paused`, `resumed` or `outcome`), `time`, `execution`, `executionUID`, `runbook`, `runbookGeneration`, `mode`, `targetNamespace`, `targetKind`, `targetName`, `params`, `source`, `requestedBy`, `correlationId`, `phase`, `reason`, `message`, `jobName`, `image`, `scriptHash` and `exitCode`. Fields without a value are left out. Parameters must therefore never contain secrets. Pausing and resuming write a line with `event` set to `paused` or `resumed`, and with `runbook`, `runbookGeneration`, `reason` and `message`. Deciding an outcome writes a line with `event: outcome`, plus `outcome` and `alertResolvedAt`.

## 16. Notifications

The leading controller posts events to the receivers in ConfigMap `bookrunner-notifications`. Without that ConfigMap, notifications are off. The file is not part of the chart. `version` must be `v1alpha1`.

Events are `finished`, `outcome`, `paused` and `resumed`. `finished` waits until the finalizer is gone. `outcome` waits only while `finished` is still due for the same receiver. Age is measured from the event time. An event the loop has already seen is `Dropped` when it becomes older than 1 hour. An event that was already older than 1 hour when first seen is ignored.

The controller records delivery with a merge patch on `status.notifications`. Other status writes keep the resource version they read. Pause events, audit lines and final-phase metrics are written only after the status save succeeds.

Webhook messages use the JSON format in `docs/notification-v1.schema.json`. Slack messages are plain text, at most one per second. `Rejected` and `Expired` are grouped by phase, runbook and reason.

## 17. Web UI

The optional service `bookrunner-ui` watches Runbooks and executions in the runbooks namespace and serves HTML. It is off unless `ui.enabled` is true. It has no login. Whoever can open it sees every run and runbook.

It keeps objects in memory after removing `metadata.managedFields`, `spec.job.script`, and every annotation except `bookrunner.github.io/alert-starts-at`, `bookrunner.github.io/alert-resolved-at` and `bookrunner.github.io/resume-request`. The informer cache stores the same stripped objects. Active and waiting use `internal/rules`. "Being checked" is `rules.RunbookProcessed`. Reason names live in `api/v1alpha1`. Watch errors, a failed API check, or an unread Lease show "Data may be out of date" after 30 seconds. Watch errors clear after 90 seconds without one.

The execution list accepts `runbook`, repeated `phase`, `namespace`, `mode`, `source`, `outcome`, `since` (`1h`, `24h`, `7d`) and `page`. `since` and "last 24 hours" use `creationTimestamp`. An empty phase is shown as New and matches `phase=Pending`. Unknown parameters and unknown `phase` values are ignored. `page` past the end shows the last page. Active filters are always shown.

The service account `bookrunner-ui` may `get`, `list` and `watch` Runbooks and executions in the runbooks namespace, and `get` Lease `bookrunner-controller` in the system namespace. It has no ClusterRole.

The chart creates no Ingress. Port 8081 is open. Port 8080 is closed unless `ui.networkPolicy.from` is non-empty. An empty `from` list must omit the 8080 rule, because Kubernetes treats an empty `from` as everyone. Only `GET` and `HEAD` are allowed. Pages set `Content-Security-Policy: default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin` and `Cache-Control: no-store`.
