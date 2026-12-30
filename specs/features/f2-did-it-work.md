# F2: Did it work?

**Status:** proposal, revised after review on 30 December 2026 · **Size:** M · **Needs:** F1, which is implemented

This file is complete on its own. Rules that it does not mention stay as they are in `contracts.md`.

## Problem

`Succeeded` means that the script ended with exit code 0. It does not mean that the alert cleared. Without that, nobody can tell if a runbook deserves `Auto`.

## Goals

- Record for each alert-triggered run whether the alert cleared in time
- Give a rate per runbook and mode
- Skip runs whose alert has already cleared

## Not included

- Proof that the run fixed the problem. The result only says that the alert cleared after it
- A separate verification script. A runbook can check its own work and exit with 1
- Outcomes for manual runs and for F7

## Overview

1. The trigger service marks each execution it creates with the alert's fingerprint and start time.
2. When the alert clears, the trigger service writes the time to an annotation on the matching executions. It writes nothing else.
3. The controller reads the annotation. It cancels runs that have not started, and records an outcome for runs that have ended.

## API

```yaml
# Runbook
spec:
  policy:
    resolveWithin: 15m                    # new

# RunbookExecution
metadata:
  labels:
    bookrunner.github.io/alert-fingerprint: b1946ac92492d234
  annotations:
    bookrunner.github.io/alert-starts-at: "2027-01-12T03:11:58.412Z"
    bookrunner.github.io/alert-resolved-at: "2027-01-12T03:14:40.107Z"
status:
  resolved:
    resolveWithin: 15m                    # new, optional
  outcome:                                # new, optional
    result: Resolved                      # Resolved, NotResolved or AlreadyResolved
    alertResolvedAt: "2027-01-12T03:14:40Z"
    decidedAt: "2027-01-12T03:14:41Z"
```

| Field | Rule |
|---|---|
| `policy.resolveWithin` | Default `15m`. Same pattern and validation as `startWithin`. The default is set in the CRD, so it also applies to existing Runbooks |
| `status.resolved.resolveWithin` | Copied from the Runbook when the run starts. A later change does not affect the run |
| `alert-starts-at`, `alert-resolved-at` | RFC 3339 in UTC, with the fraction of a second as Alertmanager sent it |
| `status.outcome` | Written once, never changed |

`kubectl get rbx` gets a column `Outcome`.

**An execution is tracked** if its source is `alertmanager` and it has a valid `alert-starts-at`. Everything below applies only to tracked executions. Manual runs, and alert runs created before the upgrade, therefore get no outcome instead of a wrong `NotResolved`.

## Trigger service

### Creating an execution

The label and `alert-starts-at` are set when the execution is created. If the fingerprint is not a valid label value, both are left out, and the execution is not tracked. Alertmanager sends 16 hexadecimal characters, so this should not happen.

### Receiving a resolved alert

For an alert with `status: resolved`, these checks apply in this order:

| Check | Result |
|---|---|
| Label `bookrunner_internal: "true"` | Ignored, counted as `internal`. This check now comes before the status |
| `fingerprint` is missing or not a valid label value, or `endsAt` is missing or zero | Ignored, counted as `missing_value` and logged |
| Otherwise | Executions are looked up, see below. Counted as `resolved`, even if none is found |

- **`maxAlertAge` does not apply.** An alert that fired for hours has an old `startsAt`.
- **Routes are not used.** They may have changed, and the pod may be gone. This also works while the routes are invalid.
- **The alert's `startsAt` is not used,** see "Finding the right runs".

`/explain/alertmanager` still reports `resolved` and changes nothing.

### Finding the right runs

The trigger service lists executions by the fingerprint label, in the runbooks namespace, directly from the API server. It annotates every execution that meets all of these:

- it is tracked
- its `alert-starts-at` is not later than the resolved alert's `endsAt`
- it has no `alert-resolved-at`
- it has no `status.outcome`, and its phase is not `Rejected` or `Expired`

It writes `endsAt` with a merge patch that contains only this annotation.

**Why the times are compared this way**

- **`creationTimestamp` is not used.** Kubernetes stores it in whole seconds, so a run created in the same second as the alert would look older than the alert.
- **The resolved alert's `startsAt` is not used.** Alertmanager keeps the earliest start time when several Prometheus replicas send the same alert, so it can become earlier. Alertmanager holds alerts in memory, so after a restart it can also become later.
- **A run of an earlier occurrence** normally has its annotation or outcome already, so it is not touched. If its own resolved alert was lost, it can get the later time. That is still correct: the alert was clear by then at the latest. A time outside the window gives `NotResolved`, as it would without any annotation.
- **A run of a newer occurrence** is not touched by a late message about the old one, because it started after that `endsAt`.

### Results of the patch

| Result | Action |
|---|---|
| The execution no longer exists | Ignored |
| Refused, and a new read shows that the annotation is now set | Ignored. Another request was faster |
| Refused for another reason | Counted as `refused` with an empty `route`, and logged. Response 200. This series is also set to 0 at startup, so that `BookrunnerExecutionRefused` sees the first one |
| Any other API error in the list or the patch | 503 for the whole request, after all alerts were processed. Sending it again is safe |

## Cancelling a run whose alert has cleared

### Evaluation order

There is one new rule, directly after rule 2. All others keep their number and order.

| # | Check | Result if it fails |
|---|---|---|
| 1 | The Runbook exists | Rejected, `RunbookNotFound` |
| 2 | The start deadline has not passed | Expired, `StartDeadlinePassed` |
| **2b** | The execution is not tracked, or has no valid `alert-resolved-at` | Expired, `AlertResolved` |
| 3a to 11 | As in `contracts.md` | |

Restarting a workload that has already recovered does more harm than good.

### What the annotation does in each state

The cut-off is the moment when `jobName` is written, as it is for suspending and pausing.

| State when the annotation arrives | Effect |
|---|---|
| Phase is empty, or Pending with any `WaitingFor…` reason | Expired, `AlertResolved` |
| `PreparingAccess` | Expired, `AlertResolved`. Access and lock are removed, and capacity is free again |
| `Starting` | The run continues. Only the outcome is affected |
| `Running` without `startedAt`, for example while the image is pulled | The run continues. Only the outcome is affected |
| `Running` with `startedAt` | The run continues. Only the outcome is affected |
| Final phase, no outcome yet | The outcome is decided |
| Final phase with an outcome | No effect |

- **`PreparingAccess`:** the first step of the repeated check becomes "Rules 1, 2 and 2b". Rule 2b must come before the wait for rule 3a. Otherwise a cleared alert would keep its capacity while the Runbook is being processed.
- **Arriving just before `jobName` is written:** the controller's update then fails with a conflict, because the object has changed. The controller must evaluate the rules again. It must not repeat the write with the new version.
- **`AlertResolved`** is `Expired`, so it does not count for the limits or for pausing.

## Deciding the outcome

An outcome is decided if the execution is tracked, its phase is `Succeeded`, `Skipped` or `Failed`, and `startedAt` and `status.resolved.resolveWithin` are set. All others never get one.

`startedAt` and `finishedAt` have whole seconds. `alert-resolved-at` is therefore cut to whole seconds first. This value is called *cleared* here, and is stored as `alertResolvedAt`.

The first row that matches applies:

| # | Condition | Result |
|---|---|---|
| 1 | *cleared* is set, and not later than `startedAt` | `AlreadyResolved` |
| 2 | *cleared* is set, and not later than `finishedAt` + `resolveWithin` | `Resolved` |
| 3 | *cleared* is set, and later than that | `NotResolved`, with `alertResolvedAt` |
| 4 | It is not set, and it is now `finishedAt` + `resolveWithin` + 10 minutes or later | `NotResolved` |
| 5 | Otherwise | No decision yet. Evaluated again at the time in row 4 |

- **The same second as `startedAt` counts as already cleared.** A script cannot have fixed the problem in that time. The end of the window is included.
- **Rows 1 to 3 are decided at once,** when the run has ended and the annotation is there. Row 3 does not wait for the 10 minutes.
- **An outcome never changes.** An annotation that arrives after `NotResolved` was written has no effect.
- **The recorded times decide, not the time of the check.** If the controller was down, it checks rows 1 to 3 first after the restart, even if the time in row 4 has passed.
- **It comes last.** The end sequence must be finished first, so an outcome never delays the removal of access or the lock. The outcome never changes the phase.
- **The 10 minutes** give Alertmanager time to send the message, see "Alertmanager settings".

### Dry runs also get an outcome

They show how often the alert clears without any action. Compare `Auto` with that number, not with zero: if 60% of alerts clear in dry run and 65% in `Auto`, the runbook does very little.

## Metrics

`bookrunner_execution_outcomes_total` is a counter with the labels `runbook`, `mode` and `result`. `mode` comes from `status.resolved.mode`.

- It is increased once, after `status.outcome` was written successfully for the first time. If the controller stops between the two, that one is not counted.
- When the leader first sees a Runbook, it sets the series for every mode and result to 0. Otherwise `increase()` misses the first outcome after each restart, which matters for runbooks that rarely run.

Rate of cleared alerts over 7 days:

```text
sum by (runbook, mode) (increase(bookrunner_execution_outcomes_total{result="Resolved"}[7d]))
/
sum by (runbook, mode) (increase(bookrunner_execution_outcomes_total{result=~"Resolved|NotResolved"}[7d]))
```

`AlreadyResolved` is counted, but it is left out of the rate, because the run could not have helped.

## Audit log

Deciding an outcome writes one line with `event: outcome`. It has the usual fields of the execution, plus `outcome` and `alertResolvedAt`. A run cancelled by rule 2b writes a normal `phase` line.

## Permissions

### Role

The chart moves all execution rights of the trigger service from its ClusterRole to a new Role in `namespaces.runbooks`:

```yaml
- apiGroups: ["bookrunner.github.io"]
  resources: ["runbookexecutions"]
  verbs: ["create", "get", "list", "patch"]
```

The ClusterRole keeps only the reads for the owner lookup. The trigger service must have no rights on `runbookexecutions/status`. Otherwise it could mark any run as successful.

### Admission policy

`patch` alone would allow more than the annotation. This policy limits it to the trigger service account, to `UPDATE`, and to one annotation that can be written once:

```yaml
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata:
  name: bookrunner-guarded-trigger
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - apiGroups: ["bookrunner.github.io"]
        apiVersions: ["v1alpha1"]
        operations: ["UPDATE"]
        resources: ["runbookexecutions"]
  matchConditions:
    - name: trigger-user
      expression: "request.userInfo.username == 'system:serviceaccount:{{ .Values.namespaces.system }}:bookrunner-trigger'"
  variables:
    - name: key
      expression: "'bookrunner.github.io/alert-resolved-at'"
    - name: before
      expression: "has(oldObject.metadata.annotations) ? oldObject.metadata.annotations : {}"
    - name: after
      expression: "has(object.metadata.annotations) ? object.metadata.annotations : {}"
  validations:
    - expression: "object.spec == oldObject.spec"
      message: the trigger service may not change the spec
    - expression: "(has(object.metadata.labels) ? object.metadata.labels : {}) == (has(oldObject.metadata.labels) ? oldObject.metadata.labels : {})"
      message: the trigger service may not change labels
    - expression: "(has(object.metadata.finalizers) ? object.metadata.finalizers : []) == (has(oldObject.metadata.finalizers) ? oldObject.metadata.finalizers : [])"
      message: the trigger service may not change finalizers
    - expression: "(has(object.metadata.ownerReferences) ? object.metadata.ownerReferences : []) == (has(oldObject.metadata.ownerReferences) ? oldObject.metadata.ownerReferences : [])"
      message: the trigger service may not change owner references
    - expression: "variables.before.all(k, k in variables.after && variables.after[k] == variables.before[k])"
      message: the trigger service may not change or remove existing annotations
    - expression: "variables.after.all(k, k == variables.key || k in variables.before)"
      message: the trigger service may add only the alert-resolved-at annotation
    - expression: "variables.key in variables.after && variables.after[variables.key].matches('^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]+)?Z$')"
      message: alert-resolved-at must be a UTC time
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata:
  name: bookrunner-guarded-trigger
spec:
  policyName: bookrunner-guarded-trigger
  validationActions: ["Deny"]
```

It does not affect the controller or people. `config/admission/policies.yaml` gets the same policy with the default namespace names.

## Runbook status

`RetentionTooShort` also applies if `resolveWithin` + 10 minutes is longer than the retention. The message names `resolveWithin`.

## Alertmanager settings

- **`send_resolved` must be on.** It is the default for webhooks. Without it, every outcome is `NotResolved`, and no run is cancelled.
- **`group_interval` decides how fast a cleared alert is reported.** The default is 5 minutes. It must be clearly below 10 minutes. Otherwise outcomes can be wrongly `NotResolved`.
- **A short `group_interval` is better for this route,** because waiting runs are then cancelled sooner. The chart's `AlertmanagerConfig` gets `groupInterval`, with the new value `alertmanagerConfig.groupInterval: 1m`. With `groupBy: ["..."]` this does not cause more messages for alerts that stay the same.

### Documentation: try the runbook first, then page

For a runbook in `Auto` with a good rate, the pager can wait:

```yaml
route:
  receiver: pager
  routes:
    - matchers: [ 'alertname="BookrunnerTest"' ]
      receiver: bookrunner
      group_by: ['...']
      group_wait: 0s
      group_interval: 1m
      continue: true
    - matchers: [ 'alertname="BookrunnerTest"' ]
      receiver: pager
      group_by: ['...']
      group_wait: 5m
```

If the alert clears within 5 minutes, nobody is paged. `group_by: ['...']` puts each alert in its own group. Otherwise a new alert can join an existing group and does not get the 5 minutes. The cost is that every page for this alert comes 5 minutes later.

## Failure cases

| Case | Result |
|---|---|
| The execution was deleted | No match, ignored. If it is deleted before the decision, no outcome is counted |
| The controller was down when the time passed | It decides after the restart, from the recorded times |
| A firing alert is delivered for the first time after it cleared, and the resolved one was already processed | The run starts and ends as `NotResolved`. Accepted: Alertmanager reports an alert as resolved only after it was reported as firing, so this needs two Alertmanager replicas that are out of step |
| `alert-resolved-at` is not a valid time | Treated as not set. The policy prevents this for the trigger service |
| The clocks of Alertmanager and the cluster differ | The result can be wrong by that difference. Accepted |

## Changes to other files

**`contracts.md`,** together with the code:

| Section | Change |
|---|---|
| 3, evaluation order | Add rule 2b |
| 3, phases and reasons | Add `AlertResolved` to `Expired` |
| 3, what is recorded | Add `resolveWithin`, and a new part for the outcome |
| 4, `PreparingAccess` | Step 1 becomes "Rules 1, 2 and 2b" |
| 6, Runbook status | `RetentionTooShort` also covers `resolveWithin` |
| 9, HTTP responses | A resolved alert is no longer ignored. Add the checks, `missing_value` and the errors |
| 9, routing explain | Resolved alerts are reported and change nothing |
| 15, names | Add the label, both annotations, the metric, the policy and the audit fields |

**Code:** `status.resolved` is filled in two places in `internal/controller/execution.go`, in `start` and `continuePreparing`. Both need `resolveWithin`.

**Release notes**

- All runbooks get `resolveWithin: 15m`.
- Alert runs that have not started are now cancelled when their alert clears.
- The CRDs must be upgraded before the services.
- Alertmanager must send resolved alerts.

## Done when

**Finding runs**

- [ ] A run created in the same second as its alert is found
- [ ] A resolved alert with an earlier, and one with a later, `startsAt` than the original both find the run
- [ ] A late message about an old occurrence does not touch the run of a newer one
- [ ] A run that has an annotation or an outcome is not changed by a later occurrence
- [ ] A resolved alert older than `maxAlertAge` is processed
- [ ] A resolved alert without `fingerprint` or `endsAt`, or with a fingerprint that is not a valid label value, returns 200, counts as `missing_value` and changes nothing
- [ ] Resolved alerts from Bookrunner itself, and calls to explain, change nothing
- [ ] An API error returns 503, and sending the request again completes it

**Cancelling**

- [ ] Each row of the state table has a test
- [ ] In `PreparingAccess`, a cleared alert ends the run even while the Runbook's new generation is not processed
- [ ] An annotation that arrives just before `jobName` is written creates no Job

**Outcome**

- [ ] Each row of the decision table has a test, including the same second as `startedAt`, the last second of the window and the first one after it
- [ ] After a restart, an annotation written in the meantime gives the right outcome, even if the time for `NotResolved` has passed
- [ ] An outcome never changes, and each run is counted at most once
- [ ] Manual runs, runs without `startedAt` and runs from before the upgrade get no outcome
- [ ] The first outcome after a restart is visible in the 7-day rate

**Permissions**

- [ ] The trigger service can write the annotation once. It cannot change it, write an empty or invalid value, or change the spec, labels, finalizers, owner references or other annotations
- [ ] It cannot write the status, and it has no access to executions in other namespaces
- [ ] The policy works with other names for both namespaces, and does not affect the controller
