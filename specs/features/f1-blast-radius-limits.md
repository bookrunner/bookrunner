# F1: Blast-radius limits

**Status:** proposal, revised after two reviews on 30 December 2026 · **Size:** M · **Needs:** none

This file is complete on its own. It needs nothing from F2 to F7. The full order with all features is in [README.md](README.md), for information only.

## Problem

The lock and the run limit both apply per target. If a node fails and 200 alerts fire for 200 workloads, Bookrunner starts 200 Jobs. A broken runbook also keeps running, and failing, on every new target.

## Goals

- Cap how many runs are active at once, overall and per runbook
- Cap how many runs one runbook can start in a period
- Stop a runbook that keeps failing until a person looks at it

## Not included

- Priorities, fair queues or a guaranteed order
- A global stop switch. The command in section 11 of `contracts.md` covers it

## API

```yaml
spec:
  policy:
    limit: { count: 3, window: 24h }        # existing, per target
    totalLimit: { count: 20, window: 1h }   # new, across all targets
    maxConcurrent: 5                        # new, active runs of this runbook
    pauseAfterFailures: 3                   # new, 0 turns it off
status:
  failuresCountedSince: "2027-01-12T03:00:00Z"   # new
  lastResumeRequest: "2027-01-12T02:59:58Z"      # new
  conditions:
    - type: Paused                               # new
```

| Setting | Default | Allowed values |
|---|---|---|
| `policy.totalLimit` | 20 in 1h | Same type and validation as `limit` |
| `policy.maxConcurrent` | 5 | 1 to 100 |
| `policy.pauseAfterFailures` | 3 | 0 to 20 |
| Helm `controller.maxConcurrentExecutions` | 10 | 1 to 500 |

- The CRD must refuse values outside these ranges, as it does for `limit`. The controller must refuse to start with an invalid Helm value.
- The defaults are set in the CRD, so they also apply to Runbooks that already exist.
- Leaving out `totalLimit` means 20 per hour. Like `limit`, it can never be unlimited.
- `pauseAfterFailures` must be a pointer (`*int32`) in the Go type. Otherwise a Go client drops the value 0, and the API server replaces it with 3.

## Evaluation order

This replaces the table in section 3 of `contracts.md`. **The lock is now checked last.** Rules 1 to 7 are unchanged, except for 3a, which also covers resume requests, and the new 4b.

| # | Check | Result if it fails |
|---|---|---|
| 1 | The Runbook exists | Rejected, `RunbookNotFound` |
| 2 | The start deadline has not passed | Expired, `StartDeadlinePassed` |
| **3a** | The controller has processed the Runbook's current generation **and its latest resume request** | Pending, `WaitingForRunbook` |
| 3b | The Runbook is `Ready` | Rejected, `RunbookNotReady` |
| 4a | The Runbook is not suspended | Rejected, `Suspended` |
| **4b** | The Runbook is not paused | Rejected, `RunbookPaused` |
| 5 | The requester is allowed | Rejected, `RequesterNotAllowed` |
| 6 | Parameters and target are valid | Rejected, `InvalidParams` |
| 7 | The target namespace exists, is in scope and is not protected | Rejected, `OutOfScope` |
| 8 | The limit for this target is not reached (was rule 9) | Rejected, `LimitReached` |
| **9** | The total limit is not reached | Rejected, `TotalLimitReached` |
| **10** | There is capacity for another run | Pending, `WaitingForCapacity` |
| 11 | The lock is free, or already held by this execution (was rule 8) | Pending, `WaitingForLock` |

**Rule 3a** fails if the annotation `bookrunner.github.io/resume-request` is not empty and differs from `status.lastResumeRequest`. Without this, an execution created just after a resume request could be rejected as `RunbookPaused`, and that would be final. Now it waits until the request is processed, as it does after a spec change.

There is only this one order. If neither capacity nor the lock is available, the reason is `WaitingForCapacity`.

**Changed behaviour:** an execution that waits for a lock is now rejected as soon as the limit for its target is reached. Before, it was rejected only after it got the lock.

### Start sequence

Steps that are not listed stay the same.

- **Step 1** evaluates rules 1 to 10, instead of 1 to 7. An execution that is rejected or waits for capacity never takes the lock.
- **Step 3** takes the lock. If another execution holds it, the reason is `WaitingForLock`.
- **Step 4** evaluates all rules again.

**An execution that is not active holds nothing.** If a rule fails in step 1, 3 or 4, the controller must first remove the RoleBinding, the service account, the script ConfigMap, every lock this execution holds, and the annotation `bookrunner.github.io/access-started-at`. Only then does it write the new status. The one exception is rule 3a for an active execution, see below.

Removing the annotation matters because it starts the 30 seconds for `AccessSetupFailed`. Today it is never cleared, so an execution that waits and comes back later could fail at once.

All reads still go directly to the API server. There is no exception for the new rules.

## Active runs

An execution is active, and uses capacity, in these states:

| State | Active |
|---|---|
| Empty phase | No. It has not passed the rules |
| Pending with `WaitingForRunbook`, `WaitingForCapacity` or `WaitingForLock` | No |
| Pending with `PreparingAccess` or `Starting` | Yes |
| `Running` without `startedAt`, for example while the image is pulled | Yes |
| `Running` with `startedAt` | Yes |
| `Running`, and the Job has ended but its pod is not confirmed as stopped | Yes |
| Any active state above, and the execution is being deleted | Yes, until the object is gone |
| Final phase, even if the finalizer is still there | No |

### Rules for an execution in `PreparingAccess`

The controller evaluates the rules again every second during this time, in this order:

1. **Rules 1 and 2.** If one fails, the run ends and everything is released.
2. **Rule 3a.** If it fails, the execution stays in `PreparingAccess` and is evaluated again after 1 second. Nothing is created, removed or written, and it still uses capacity. The target is not compared yet.
3. **Does it still hold the lock for the target that the current Runbook gives?** If not, everything is released, and it is evaluated in the same round like a new execution, with all rules. If the target cannot be worked out, rule 6 rejects it.
4. **Rules 3b to 7.** If one fails, the run is rejected and everything is released.
5. **Rules 8 to 11 pass.** The execution met the limits when it entered `PreparingAccess`, and it holds the lock.

Why:

- **Lowering a limit or a cap never stops an active run.** This applies to `limit`, `totalLimit`, `maxConcurrent` and the overall cap. To stop a run that is being prepared, suspend the runbook or delete the execution.
- **Waiting for rule 3a in place:** the rule fails for a moment after every spec change. Releasing everything would let a harmless change, or a lowered limit, send runs back. The wait ends when the Runbook controller has processed the change, and at the latest at the start deadline.
- **Starting again for a new target:** its limits have not been checked yet, so they must apply.

## Capacity

Rule 10 fails if either cap is reached, not counting the execution itself:

- **Per runbook:** active executions of this Runbook, compared with `maxConcurrent`
- **Overall:** all active executions, compared with `controller.maxConcurrentExecutions`

The lower one wins in practice. Both give the reason `WaitingForCapacity`, and the message says which cap was reached, for example "5 of 5 runs of restart-workload are active".

**Waiting.** An execution with `WaitingForCapacity` is evaluated again after a random time between 20 and 30 seconds, and when its Runbook changes. There is no separate wake-up when a run ends. A free place can therefore stay unused for up to 30 seconds. `WaitingForLock` and all other states keep their interval of 1 second.

**API load.** One evaluation needs about four reads, so 200 waiting executions need about 32 per second. The controller must set its client limits to 50 requests per second with a burst of 100. The usual default of 20 would also slow down the runs that are active.

**After a cap is lowered,** active runs continue, and new ones wait until enough have ended.

## Total limit

`totalLimit` counts these executions of the Runbook, for all targets and not counting the execution itself:

1. those with `startedAt` within the window, whatever their result
2. active ones without `startedAt`

| | `limit` | `totalLimit` |
|---|---|---|
| Applies to | One runbook and one target | One runbook, all targets |
| Counts started runs within the window | Yes | Yes |
| Counts active runs that have not started | No. The lock allows only one per target | Yes. Otherwise many could pass before the first one starts |
| Counts dry runs, manual runs, exit code 10 and failures | Yes | Yes |
| Counts runs that never started and have ended | No | No |

- **Setup failures** such as `AccessSetupFailed`, `JobCreationFailed` and `ImagePullFailed` stop counting when they end, because no script ran. Pausing is the protection against repeated ones. With `pauseAfterFailures: 0` there is none, which is accepted.
- **It rejects instead of waiting.** Waiting would only spread 200 restarts over half an hour.
- **A rejection is final.** The alert keeps the same start time, so no new execution is created while it keeps firing. A person handles it.

## Counting correctly

Two executions must not both take the last place. The controller therefore holds one lock inside its process from the direct list of executions in step 4 until `PreparingAccess` is written to the API server. This must also be correct with more than one worker.

The ClusterRole check in step 4 happens between these two points, so the lock covers it too. If that check fails, the lock is released without `PreparingAccess` being written. An execution that is already active does not need this lock.

During a change of leader, the caps can be exceeded by a few runs. This is accepted, because the lock per target still prevents two runs on one target.

## Pausing

### When a runbook is paused

One pure function decides whether the runbook has failed too often:

1. Take the Runbook's executions with phase `Succeeded`, `Skipped` or `Failed`, and `finishedAt` later than `failuresCountedSince`.
2. Sort them by `finishedAt`, newest first, then by name.
3. If the first `pauseAfterFailures` are all `Failed`, the runbook must be paused. If there are fewer, it must not.

- **`Rejected` and `Expired` are skipped.** Three failures with rejections between them still pause the runbook.
- **Every `Failed` counts,** including runs that never started, dry runs, manual runs, and runs whose pod was evicted. During a node failure, pausing is the safer choice.
- **Targets do not matter.** Three failures on one broken target also pause the runbook for all others. This is intended. Owners who do not want it can raise the number.
- **0 turns it off.**

### Who writes it

The Runbook controller sets the condition, so that only one part of the code writes the Runbook status. It must be triggered when an execution of the Runbook reaches a final phase.

Rule 4b fails if `Paused` is `True`, **or** if the function above says that the runbook must be paused. Otherwise another run could start in the moment between the third failure and the condition.

The condition does not depend on the failed executions afterwards. The runbook stays paused when retention deletes them.

| `Paused` | Reason |
|---|---|
| `True` | `ConsecutiveFailures`. The message names the failed executions |
| `False` | `NotPaused`, `SpecChanged` or `Resumed` |

### What happens to existing executions

This is the same as for suspending a runbook.

| Execution | Result |
|---|---|
| Waiting for anything | Rejected, `RunbookPaused` |
| `PreparingAccess` | Rejected, `RunbookPaused`. Its access and lock are removed |
| `Starting` | Continues. `jobName` is written, so the rules are not evaluated again |
| `Running` | Continues |

### Resuming

**1. The spec changes.** With every new generation, the controller sets `failuresCountedSince` to the current time and `Paused` to `False`.

- This happens whether or not the runbook was paused. Failures of an old script say nothing about the new one.
- Any change counts, including `description`, `suspended` or setting `pauseAfterFailures` to 0. The worst case is that the runbook runs and fails three more times.
- Fixing the ClusterRole does not change the Runbook. It must then be resumed by hand.

**2. Someone asks for it:**

```bash
kubectl -n runbooks annotate runbook sample-failure --overwrite \
  bookrunner.github.io/resume-request="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

- **The value is only compared, never read as a time.** If it is not empty and differs from `status.lastResumeRequest`, the controller stores it there, sets `failuresCountedSince` to its own current time, and sets `Paused` to `False`. Clock differences therefore do not matter.
- If the runbook is not paused, the value is stored and `failuresCountedSince` is still reset.
- If a pause and a new request are found together, the request wins.

**In both cases,** rule 3a holds back executions until the controller has processed the change. An execution that was already rejected stays rejected.

The controller does not change `spec.suspended` or the annotation, so Argo CD sees no difference.

### Existing runbooks

If `failuresCountedSince` is empty, the controller sets it to the current time. Until then, no execution counts. An upgrade therefore never pauses a runbook because of old failures.

## Metrics, alerts, events and audit

| Metric | Type | Labels |
|---|---|---|
| `bookrunner_executions_active` | Gauge, see "Active runs" | `runbook` |
| `bookrunner_executions_waiting` | Gauge, executions that are Pending but not active | `reason` |
| `bookrunner_runbook_paused` | Gauge, 0 or 1 | `runbook` |

- `reason` is `WaitingForRunbook`, `WaitingForCapacity` or `WaitingForLock`. All three are always reported, also with the value 0.
- Only the leader reports these gauges. The other replica would otherwise report the same values again. They may be read from the cache.

| Alert | Condition |
|---|---|
| `BookrunnerRunbookPaused` | `max by (runbook) (bookrunner_runbook_paused) == 1` |
| `BookrunnerStormRejected` | `sum by (runbook) (increase(bookrunner_executions_total{reason="TotalLimitReached"}[15m])) > 0` |

- Both alerts carry `bookrunner_internal: "true"`.
- `increase()` misses the first event of a new series. When the leader first sees a Runbook, it must therefore set these two series to 0: `runbook="<name>", phase="Rejected", reason="TotalLimitReached", mode=""` with `source="alertmanager"` and with `source="manual"`. `mode` is empty because a rejected execution has no `status.resolved`.

**Kubernetes events** on the Runbook: `Paused` (Warning) and `Resumed` (Normal). `Resumed` is sent only if the runbook was paused, for a spec change as well as for a request. The message says which one it was. The audit log follows the same rule.

The controller's Role in the runbooks namespace needs `create` and `patch` on `events`. Today it has them only in its own namespace.

**Audit log:** every line gets a field `event`, which is `phase` for existing lines. Pausing and resuming write a line with `event` set to `paused` or `resumed`, and with `runbook`, `runbookGeneration`, `reason` and `message`.

## Runbook status

`RetentionTooShort` also applies if `totalLimit.window` is longer than the retention. The message says which window is meant.

## Changes to other files

**`contracts.md`,** together with the code:

| Section | Change |
|---|---|
| 3, evaluation order | Replace the table. "Rule 8 passes for the holder" becomes rule 11. Rule 3a also covers resume requests. Add the table for `PreparingAccess` |
| 3, phases and reasons | Add `WaitingForCapacity`, `TotalLimitReached` and `RunbookPaused` |
| 3, pending reasons | Add `WaitingForCapacity`: rule 10 does not pass. `WaitingForLock` now refers to rule 11 |
| 3, run limit | "A busy target makes an execution wait. A reached limit rejects it. Nothing else waits." becomes "A busy target or missing capacity makes an execution wait. A reached limit rejects it." Add the comparison table from "Total limit" |
| 4, start sequence | Step 1 evaluates rules 1 to 10. An execution that is not active holds nothing. If the target changes, everything is released, not only the lock |
| 6, Runbook status | Add `Paused`, and `totalLimit.window` for `RetentionTooShort` |
| 9, routing explain | It also does not check pausing, the total limit or capacity |
| 11, suspending | Add how to resume a paused runbook |
| 15, names | Add the metrics, alerts, annotation and audit field |

**Samples and tests:** the new defaults would get in the way during development.

- All sample runbooks set `totalLimit: { count: 100, window: 1h }`, like their `limit`.
- `sample-failure` and `sample-sleep` set `pauseAfterFailures: 0`, because they fail on purpose.
- The shared test runbook in `internal/controller/helpers_test.go` sets both.

**Release notes:** existing runbooks get all three limits after the upgrade, even if their file does not mention them.

## Failure cases

| Case | Result |
|---|---|
| The controller restarts during a storm | Counts are read again from the stored executions |
| The controller stops between the third failure and the condition | Rule 4b still rejects new runs. The condition is set after the restart |
| Someone deletes failed executions before the runbook is paused | They no longer count |
| `maxConcurrent` is higher than the overall cap | Allowed. The overall cap applies |

## Done when

**Capacity and total limit**

- [ ] 200 executions for 200 targets are created together, with `totalLimit` 20 in 1h, `maxConcurrent` 5, `startWithin` 30m, and a test that completes each Job within a few seconds. Exactly 20 start, 180 end as `TotalLimitReached`, and none expires
- [ ] In that test, no more than 5 are active whenever an execution enters `PreparingAccess`
- [ ] The same holds with several workers
- [ ] Two runbooks with `maxConcurrent` 5 and an overall cap of 6 never have more than 6 active runs together
- [ ] An execution waiting for capacity has no lock, finalizer or temporary objects, unless it had entered the start sequence before
- [ ] If neither capacity nor the lock is available, the reason is `WaitingForCapacity`
- [ ] A run that is still pulling its image counts for the capacity and the total limit
- [ ] Lowering `limit`, `totalLimit` or `maxConcurrent` while an execution is in `PreparingAccess` neither rejects it nor sends it back

**Changes during `PreparingAccess`**

- [ ] While a new generation is not processed yet, the execution stays in `PreparingAccess`, keeps its lock and access, and uses capacity. It continues afterwards
- [ ] Suspending in that state ends as `Suspended` and leaves nothing behind
- [ ] If the target changes and the limit of the new target is reached, the run is rejected and leaves nothing behind
- [ ] An execution that goes back to waiting has no lock, service account, RoleBinding, ConfigMap or `access-started-at`. When it returns after more than 30 seconds, it gets the full 30 seconds again

**Pausing**

- [ ] Three failures on three targets pause the runbook. A success in between prevents it, and rejections in between do not
- [ ] A fourth execution created right after the third failure is rejected, even if the condition is not set yet
- [ ] An execution in `PreparingAccess` is rejected and leaves nothing behind. One in `Starting` finishes
- [ ] A spec change and the annotation each resume it, and old failures do not pause it again
- [ ] An execution created after a resume request, but before it is processed, waits and then runs
- [ ] Each way of resuming sends one `Resumed` event, and none if the runbook was not paused
- [ ] The annotation works with a value in the past, and has no effect a second time with the same value
- [ ] A paused runbook stays paused after retention has deleted the failed executions
- [ ] An upgrade with three old failures does not pause the runbook

**API and metrics**

- [ ] The CRD refuses `maxConcurrent: 0`, `pauseAfterFailures: 21` and `totalLimit.count: 0`
- [ ] `pauseAfterFailures: 0`, sent by a Go client, is stored as 0
- [ ] A `totalLimit.window` longer than the retention sets `RetentionTooShort`
- [ ] The first `TotalLimitReached` after a restart triggers the storm alert
