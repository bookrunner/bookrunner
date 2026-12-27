# Bookrunner: high-level design

23 December 2026

## Summary

Bookrunner is an open-source tool that starts reviewed runbooks automatically for known Kubernetes alerts, while people keep handling everything else. Two services in each cluster do this:

- **Trigger service:** receives alerts from Alertmanager and picks the matching runbook.
- **Controller:** checks the rules and runs the runbook as a Kubernetes Job.

They communicate only through a custom resource, `RunbookExecution`. Requests therefore survive an outage of either service, and other clients can start runbooks in the same way.

Every new runbook starts in `DryRun` mode. Its script then checks the problem and reports what it would do, without changing anything.

Exact behaviour, such as rule order, locking and restarts, is defined in `contracts.md` in the repository.

## Goals and non-goals

The system should fix well-understood problems safely and leave a complete record of what it did.

**Goals**

- Run a reviewed fix for a known alert without waiting for a person.
- Give each runbook only the permissions it needs.
- Use the same runbook in every cluster, with different rules per cluster.
- Record who or what requested each run, what ran and how it ended.
- Allow new trigger sources without changing the controller.

**Non-goals**

- **Lasting configuration changes.** These go through Git, because Argo CD with self-heal reverts live changes to the fields it manages.
- **Repairing a cluster whose API server is down.** The system runs inside the cluster and depends on it.
- **Replacing alert notifications.** People are still notified as they are today.
- **A user interface.** Metrics and `kubectl` are enough.

## Architecture

The two services never call each other. The `RunbookExecution` between them is the queue, the audit record and the place where results appear.

```mermaid
flowchart LR
  am[Alertmanager] -->|sends alerts| tr[Trigger service]
  tr -->|creates| ex[RunbookExecution]
  co[Controller] -->|watches, writes result| ex
  co -->|reads| rb[Runbook]
  co -->|grants access, starts| job[Runbook Job]
  job -->|changes, only during the run| wl[Target workload]
  repo[Runbooks repository] -->|Argo CD| rb
```

Only a running execution’s temporary service account can change the target workload. The controller grants that access for one namespace and removes it when the run ends.

## Runbook and RunbookExecution

A `Runbook` defines what may run and under which rules. A `RunbookExecution` is one request to run it, at most once, plus the result.

| Resource | Part | What it holds |
| --- | --- | --- |
| Runbook | `params` | The allowed environment variables, each with a pattern its value must match |
| Runbook | `target` | Namespace, kind and name of the object the runbook acts on, filled in from parameters |
| Runbook | `policy` | Mode, allowed requesters, scope, run limit and start deadline |
| Runbook | `job` | Image, pull secrets, ClusterRole, timeout and bash script |
| RunbookExecution | `spec` | Runbook name, parameter values, and who or what triggered it. Cannot be changed after creation |
| RunbookExecution | `status` | Phase, reason, message, exit code, and what ran: parameters, image and a hash of the script |

### Scope

A runbook can include and exclude namespaces and resources, and select namespaces by label. Excludes always win, and the included namespaces must always be listed.

### Differences between clusters

The `job` part is the same everywhere. Each cluster patches only `policy`, for example `Auto` in test and `DryRun` in production. Kustomize replaces lists in these patches instead of merging them, so a cluster that sets an exclude list must repeat the base entries.

## Trigger service

The trigger service turns an alert into at most one `RunbookExecution`. It never changes workloads.

1. **Receive.** Alertmanager sends each matching alert to an authenticated webhook. Silences and inhibition rules still apply, so a maintenance silence also stops the automation.
2. **Enrich.** Alerts often name only a pod, so the service looks up the workload that owns it. Pod names change, which makes them unsuitable for locks and limits.
3. **Route.** The first matching rule selects the runbook and maps alert labels to its parameters. Alerts that started more than an hour ago are ignored by default.
4. **Create.** The execution’s name is derived from the runbook, the alert’s fingerprint and its start time. A repeated notification therefore cannot start a second run.

Each alert occurrence gets one attempt. If that run fails, is rejected or expires, a person takes over.

### Adding sources

Each source is a small adapter in front of the same enrich, route and create steps. Every source runs as its own Deployment with its own service account, so a runbook can allow some sources and not others.

The MVP has only the Alertmanager source. Log and event conditions should become alerts where possible, so they keep silences and inhibition.

## Controller

The controller decides whether an execution may run, runs it once and records the result. It treats every source the same and knows nothing about alerts.

A Job is created only if all of these are true:

- The runbook exists, is valid and is not suspended.
- The requester is on the runbook’s allowed list.
- Every parameter is declared and its whole value matches the pattern.
- The target is in scope.
- No other execution is running on the same target. Otherwise the request waits.
- The run limit for this runbook and target is not reached. Otherwise the request is rejected.
- The start deadline has not passed.

There is no approval step: the Job starts as soon as every rule passes. The controller uses the runbook as it stands at that moment, so a corrected or suspended runbook also affects requests that are still waiting.

### DryRun

`DryRun` is supported by the script, not by the controller. Both modes go through the same checks, lock, access and Job. The controller only sets `RB_DRY_RUN` to `true` or `false`.

This tests the whole path, including the script’s own checks. However, the controller cannot enforce that a dry run changes nothing, because the script has its normal permissions. Reviewers must check how each script handles it. The CRD refuses `DryRun` if a script does not mention `RB_DRY_RUN` at all.

### Access for each run

A script has no access until its run starts, and loses it when the run ends. For each execution, the controller:

1. Creates a temporary service account in the `runbooks` namespace, with a name unique to that execution.
2. Creates a RoleBinding in the target namespace that links the account to the runbook’s ClusterRole.
3. Confirms that the access is active, then creates the Job.
4. Removes the RoleBinding and the account when the Job ends.

The ClusterRoles come from Git and grant nothing until they are bound. Two runs of the same runbook use different accounts, so neither can reach the other’s namespace.

Kubernetes cannot clean up these RoleBindings by itself, because they are in a different namespace from the execution. The controller therefore uses a finalizer and regularly removes any leftovers.

### Results

The script reports its result through its exit code: 0 means success, 10 means nothing to do, and anything else means failed. Each script checks the problem before acting and verifies the result afterwards.

| Phase | Meaning |
| --- | --- |
| Pending | Being checked, or waiting for another run on the same target |
| Running | The Job has been created |
| Succeeded | The script succeeded |
| Skipped | The script found nothing to do |
| Failed | The script failed, timed out or could not start |
| Rejected | A rule did not allow the run |
| Expired | The run did not start before its deadline |

### State

All state is kept in Kubernetes objects, so a restart loses nothing. Each target is locked with a `Lease`, which only one execution can hold. Run limits are worked out from existing executions, which are kept for 168 hours by default.

The Job’s name is saved before the Job is created. If the Job is then missing after a restart, the execution fails instead of creating it again. A crash therefore cannot run a script twice.

## Security

No single component can both accept outside input and change workloads.

| Control | How it works |
| --- | --- |
| Separate identities | The trigger service can create executions and look up pod owners. The controller creates Jobs and grants their access. Each run has its own temporary service account. |
| Permissions from Git | Argo CD deploys one ClusterRole per runbook. The controller can bind these roles but cannot create or change roles. |
| Access per run | A run can read and change objects only in its target namespace, and only while it is running. |
| Guarded controller | An admission policy lets the controller bind only runbook roles, and only to temporary accounts. It blocks protected namespaces such as `kube-*`, `openshift-*` and `argocd`, and lets the controller delete only its own bindings. |
| Verified requester | A second admission policy requires `requestedBy` to match the authenticated user. |
| Untrusted input | Alert labels reach the script only as environment variables, after matching a pattern. They are never inserted into the script text. |
| Protected webhook | Requests must be authenticated, and a NetworkPolicy admits only Alertmanager. |

### Limits of these controls

- **A compromised controller could use any runbook’s permissions outside the protected namespaces.** Restrict who can deploy to its namespace or open a shell there.
- **Creating pods or Jobs in the `runbooks` namespace is powerful.** Anyone who can do so can use the accounts of runs in progress.
- **The list of protected namespaces needs an owner.** New platform namespaces must be added to it.
- **Nodes and fixed identities are not supported.** A RoleBinding cannot grant access to cluster-scoped objects. Temporary accounts do not work with identities tied to one account name, such as Azure workload identity.
- **Automatic RoleBindings may raise security alerts.** The security team should know about them before the rollout.

### Audit

A request cannot be edited after it is created, and its status records the parameters, the image and a hash of the script. The controller also logs every phase change to the long-term log store, because old executions are deleted.

## Failure behaviour

When something goes wrong, the system does nothing further and a person takes over. There are no automatic retries of a runbook.

| What fails | What happens |
| --- | --- |
| API server unavailable when an alert arrives | The webhook returns 503 and Alertmanager sends the alert again |
| Trigger service down | New alerts start no runbooks until it returns. Existing executions continue |
| Controller down | Running Jobs continue and new requests wait. Requests past their deadline expire instead of running late. Access for runs that finished meanwhile is removed when it returns |
| Image cannot be pulled | The execution fails with a clear reason and does not count towards the limit |
| Access cannot be granted | The execution fails before the script starts and does not count towards the limit |
| Script fails or times out | The execution fails and raises an alert for a person |
| The same problem keeps returning | The run limit rejects further runs, so the underlying fault stays visible |
| API server or scheduler down | No runbook can run |

Two rules follow from this:

- **Failure alerts must never start a runbook**, or a failing runbook could trigger itself.
- **Scripts must be safe to run twice.** Kubernetes can occasionally start a Job’s pod a second time, even with retries turned off.

## Repositories and deployment

Code and runbooks live in separate repositories, so changing a runbook does not need a software release.

| Repository | Contents | Checked in CI |
| --- | --- | --- |
| `bookrunner` | CRD types, trigger service, controller, sample runbooks, Helm charts and the base image for scripts | Unit and end-to-end tests, and that the two services never import each other |
| `runbooks` | Runbooks with their ClusterRoles, policy patches per cluster, and alert routes | Shell linting, CRD validation, and that every route points to an existing runbook |

The `bookrunner` repository is public and licensed under the Apache License 2.0. Each organisation that uses the tool keeps its own `runbooks` repository, which can stay private.

| Item | Value |
| --- | --- |
| Repository and Go module | `github.com/bookrunner/bookrunner` |
| API group and version | `bookrunner.github.io/v1alpha1` |
| Images | `ghcr.io/bookrunner/controller`, `ghcr.io/bookrunner/trigger`, `ghcr.io/bookrunner/runbook-tools` |
| License | Apache License 2.0 |

The platform repository is a monorepo with one Go module and one version. The services share only the CRD types:

```text
bookrunner/
  api/v1alpha1/
  cmd/
    trigger/
    controller/
  internal/
    trigger/
      pipeline/
      source/alertmanager/
    controller/
  charts/
  images/runbook-tools/
  test/e2e/
```

Each cluster runs its own trigger service and controller, so no central service holds credentials for every cluster. Runbooks, executions, temporary service accounts and Jobs live in the `runbooks` namespace, and the services run in a different one.

The admission policies need Kubernetes 1.30 or OpenShift 4.17 or later.

## MVP scope and rollout

The MVP covers the full path from alert to recorded result, with Alertmanager as the only source. It includes only sample runbooks, which print, sleep or list pods.

**Left for later**

- An approval step. Until then, a risky runbook leaves the trigger service off its allowed list, so a named person has to start it.
- Automatic retries.
- A separate cooldown. A run limit of one per time window has the same effect.
- Other trigger sources.
- Several policies for one runbook within the same cluster.
- User groups in the allowed requesters list.
- Runbooks for nodes and other cluster-scoped objects.
- Runbooks that need a fixed identity, such as Azure workload identity.

**Rollout**

1. Install in a test cluster and run the samples with `kubectl`.
2. Add the trigger service and start a sample with a test alert.
3. Add the first real runbook, first in `DryRun`, then in `Auto`.
4. Install in production with that runbook in `DryRun`. Compare its output with what on-call engineers did.
5. Switch to `Auto` in production one runbook at a time, starting with low-risk actions.

## Alternatives considered

| Alternative | Why it was not chosen |
| --- | --- |
| One service that receives alerts and runs fixes | A restart loses work, and one account would hold every permission |
| Trigger service calls the controller over HTTP | Alerts are lost or run twice when the receiving side is slow or down |
| Argo Events with Argo Workflows, Event-Driven Ansible or Robusta | Less code to write, but locks, limits and access per run would mostly remain ours to add |
| One central service for all clusters | It would need credentials for every cluster, or an agent in each one |
| Controller also creates the roles | It would need every runbook’s permissions itself, or the right to exceed its own |
| Permanent RoleBindings in every namespace | Does not scale when namespaces are created dynamically, and access stays in place between runs |
| Permanent cluster-wide access per runbook, limited by a namespace label | Runbooks could read in every namespace and would keep their access while idle |
| An LLM chooses the fix | Results are not repeatable, so it is hard to approve for changes. It could still help with diagnosis |

The main cost of the chosen design is that we own and maintain a controller.

## Open questions

None of these blocks development.

- [ ] Which real alert is fixed first? Needed for step 3 of the rollout.
- [ ] Which namespaces must be protected besides the defaults, and who maintains that list?
- [ ] Which log store keeps the audit logs, and for how long?
