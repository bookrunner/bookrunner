# Bookrunner: accepted review defaults

This file records the defaults accepted after the fourth specs review. `contracts.md` remains the primary contract and wins if the two files ever disagree. These defaults apply only where `contracts.md` is silent. "Must" is a requirement that needs a test.

IDs such as (T1) refer to the fourth review.

## 1. Admission matching (T1)

- The guarded admission policy applies only to the controller service account `system:serviceaccount:bookrunner-system:bookrunner-controller`.
- A temporary service account is recognised by both of these:
  - its name starts with `rbx-`
  - it has the label `app.kubernetes.io/managed-by=bookrunner`
- A RoleBinding created by the controller is recognised by both of these:
  - its name starts with `rbx-`
  - it has the label `app.kubernetes.io/managed-by=bookrunner`
- The controller may delete a RoleBinding only when that binding matches the RoleBinding rule above.
- The controller may bind a ClusterRole only when the role name matches `rb-*` and the subject is a temporary service account as defined above.

## 2. Rules library inputs (T2)

The rules library stays a set of plain functions with no Kubernetes calls. The controller reads the cluster and passes these facts in:

- the current Runbook, including its `Ready` condition
- the resolved target after parameter substitution
- whether the target namespace exists, and its labels
- whether the target namespace is protected
- the current time
- the executions already stored for the same runbook and target
- whether the target lock is free, or already held by this execution

The library returns the first failing rule from the evaluation order in `contracts.md`.

## 3. Missing alert identity fields (T3)

If an Alertmanager alert has no `fingerprint` or no `startsAt`, the trigger service creates no execution. It treats the alert like a missing route value: HTTP 200, counted and logged. The result label is `missing_value`.

## 4. Deadline during image pull (T3)

If `activeDeadlineSeconds` passes before the script starts:

- the reason is `ImagePullFailed` when the controller has already seen an image pull error
- otherwise the reason is `PodNotStarted`

`Timeout` is used only after the script has started.

## 5. Job creation and pull secrets (T3, T4)

- The Job copies `imagePullSecrets` from the Runbook.
- If the API server refuses to create the Job as invalid or forbidden, the execution fails with `JobCreationFailed`. A timeout or dropped connection is retried.
- `JobCreationFailed` does not count towards the limit, because `startedAt` stays empty.

## 6. End-to-end alert fixture (T6)

Chunk 10 uses this route and alert unless a later contract replaces them:

```yaml
version: v1alpha1
maxAlertAge: 1h
routes:
  - name: sample
    source: alertmanager
    match:
      alertname: BookrunnerTest
    runbook: sample-success
    params:
      RB_NAMESPACE: { from: namespace }
```

The test alert uses `alertname=BookrunnerTest`, `namespace=default`, `status=firing`, a fingerprint, and a current `startsAt`. The expected result is one `Succeeded` execution of `sample-success`.

## 7. Service NetworkPolicy (T5)

- The webhook port accepts traffic only from Alertmanager.
- The health port accepts traffic from the kubelet and from the cluster's probe path.
- The metrics port accepts traffic from the metrics scraper.
- Job pods still accept no incoming traffic.

## 8. Suspend after the start-sequence read (T8)

The controller uses the Runbook as read in step 4 of the start sequence. A suspend that arrives after that read and before the Job is created may still start that Job. The next evaluation, and every later execution, sees the suspend.
