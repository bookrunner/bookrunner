# F8: Web UI

**Status:** proposal, revised after review on 1 January 2027 · **Size:** M · **Needs:** F1, F2 and F3, which are implemented

This file is complete on its own. Rules that it does not mention stay as they are in `contracts.md`.

## Problem

Only people with access to the cluster can see what Bookrunner does, and they must read custom resources to do so. Application teams, on-call managers and new users see nothing.

## Goals

- Show the state of Bookrunner, its runs and its runbooks in a browser
- Need no cluster access and no Kubernetes knowledge
- Read only. The UI must not be able to change anything
- Stay small: one service, no database, no separate frontend project

## Phase 1: everyone sees everything

**Everyone who can open the UI can see all runs and runbooks of the cluster (D7).** There are no users, teams or roles in the UI. Whoever installs it decides who can reach it, see "Access".

### Not included in phase 1

- Login, or different views for different teams
- Any action: starting, approving, resuming, suspending or deleting
- Script text and script output
- Runs that are older than the retention
- Several clusters in one UI
- A public API. The URLs of the pages are stable, their HTML is not

"Later phases" lists what could follow.

## Overview

1. A new service, `bookrunner-ui`, watches Runbooks and executions with its own read-only account and keeps them in memory.
2. It renders HTML pages from that. All styles and scripts are part of the program.
3. The pages update themselves every 10 seconds.

## Pages

| Path | Page |
|---|---|
| `/` | Overview |
| `/executions` | List of executions |
| `/executions/<name>` | One execution |
| `/runbooks` | List of runbooks |
| `/runbooks/<name>` | One runbook |
| `/static/ui.css`, `/static/ui.js` | Style and script |

All other paths give a 404 page.

Every page has a header with the cluster name, links to the three main pages, the state of the controller, and the time of the data.

### Overview

```text
Bookrunner  prod-1        Overview  Executions  Runbooks      Controller: running

Active 3 of 10      Waiting 2 (capacity 2)      Paused 1      Failed (24h) 4

Needs attention
  restart-workload     Paused after 3 failures in a row              platform
  clean-tmp            Not ready: ClusterRole rb-clean was not found  storage

Last 24 hours
  Succeeded 41   Skipped 6   Failed 4   Rejected 12   Expired 2

Did the alert clear?                         Dry run          Auto
  restart-workload                      12 of 20 (60%)   31 of 36 (86%)
  clean-tmp                              2 of 3                    –

Latest executions
  22:14  restart-workload  payments/api  Succeeded  Alert cleared
```

| Part | Content |
|---|---|
| Active | Active executions as defined in F1, and the overall cap |
| Waiting | Pending executions that are not active, by reason. Executions without a phase count here as "new" |
| Needs attention | Runbooks that are not ready, paused or suspended, in this order and then by name, with reason and owner |
| Last 24 hours | Executions created in the last 24 hours, by final phase |
| Did the alert clear? | For each runbook and mode: `Resolved` out of `Resolved` and `NotResolved`, from all stored executions. `AlreadyResolved` is left out, as in F2. The percentage is shown from 5 results on. Sorted by name. Runbooks without a result are left out |
| Latest executions | The newest 10, in the same order as the list of executions |

**"In the last 24 hours" always means `creationTimestamp`,** here, in the lists and in the filter `since`. Each number in "Last 24 hours" links to the list of executions with `phase` and `since=24h`, and must be the same as the number of rows there. With `finishedAt` in one place and `creationTimestamp` in another, they would not match.

Active and Waiting both link to `phase=Pending&phase=Running`, which shows the two together.

### Executions

A table with time, runbook, target, mode, result, outcome and source. The newest is first, by `creationTimestamp` and then by name. 50 per page.

| Parameter | Values |
|---|---|
| `runbook` | Name |
| `phase` | One or more, by repeating the parameter: `phase=Failed&phase=Rejected` |
| `namespace` | Target namespace |
| `mode`, `source`, `outcome` | One value each |
| `since` | `1h`, `24h` or `7d`, compared with `creationTimestamp`. Default: all |
| `page` | Number from 1. Default: 1 |

- Several filters must all match. Several values of `phase` mean any of them. This is what a normal HTML form sends, so no script is needed.
- All filters and the page are in the address, so every page of a filtered list can be shared as a link. With new executions, the rows move to later pages.
- **The active filters are always shown above the list.** A reader must see it if a part of a link was ignored.
- **An execution without a phase** is shown as "New". `phase=Pending` includes it.
- An execution that is rejected before its target was worked out has no target. It is not shown if a namespace is chosen.

| Input | Result |
|---|---|
| Unknown parameter | Ignored |
| Unknown value of `phase` | Only this value is ignored. If no valid one is left, the filter does not apply |
| Unknown value of `mode`, `outcome` or `since` | The filter does not apply |
| A `runbook`, `namespace` or `source` that does not occur | An empty list. These values are not fixed, so they cannot be wrong |
| Several values of a parameter that allows one | The first one counts |
| `page` is not a number, or below 1 | Page 1 |
| `page` is after the last page | The last page |

None of these causes an error. Changing a filter goes back to page 1.

### One execution

- **Result:** phase, and the reason in plain words, see below. The script's message and exit code
- **What:** runbook and generation, mode, target, parameters, image, ClusterRole and timeout
- **Why:** source, `requestedBy`, `correlationId` and `trigger.reason`
- **Timeline:** alert started, created, script started, finished, alert cleared, outcome decided. Steps without a time are left out
- **Outcome:** `Resolved`, `NotResolved` or `AlreadyResolved`, in plain words
- **Notifications:** sent or dropped, for each receiver, from `status.notifications`. Without an entry, the line is left out

If the execution does not exist, the page returns 404 and says that it may have been deleted after the retention.

### Runbooks

The list is sorted by name. It shows name, owner, mode, state, number of executions in the last 24 hours and the last execution. The state is the first of these that applies:

| State | Condition |
|---|---|
| Being checked | The controller has not processed the current generation or the latest resume request. This is `rules.RunbookProcessed` |
| Not ready | `Ready` is `False`, with the reason |
| Suspended | `spec.suspended` |
| Paused | `Paused` is `True`, with the failed executions |
| Ready | Otherwise |

The page of a runbook also shows its description, parameters with pattern and default, target, scope, allowed requesters, limits, the clear rate and the latest 10 executions.

If the runbook does not exist, the page returns 404 and says that it may have been deleted.

### Plain words

Users do not know the reasons from `contracts.md`. The UI has one sentence for each, and shows the original reason next to it. Examples:

| Reason | Text |
|---|---|
| `TotalLimitReached` | This runbook has started too many runs recently, so this one was not started. |
| `WaitingForLock` | Another run is working on the same target. This one starts when it is done. |
| `AlertResolved` | The alert cleared before the run started, so nothing was done. |
| `OutOfScope` | This runbook may not act on this target. |

These groups need sentences:

- all phases, including no phase, and all outcomes
- all reasons of executions
- the reasons of `Ready`: `Ready`, `InvalidPattern`, `UnknownPlaceholder`, `ClusterRoleNotFound`, `ClusterRoleNotAllowed` and `RetentionTooShort`
- the reasons of `Paused`: `ConsecutiveFailures`, `SpecChanged`, `Resumed` and `NotPaused`

A value without a sentence is shown as it is. A test goes through the lists in `api/v1alpha1`, see "Reading", and fails if one has no sentence.

### Display

- Colours are always combined with text, so that a state does not depend on colour alone.
- Times are written as `<time>` elements in UTC, and the script changes them to the time zone of the browser.
- Lists and details work at a width of 400 pixels.
- Light and dark follow the setting of the browser.

## Data

### Reading

- The service watches Runbooks and executions in the runbooks namespace.
- Before an object is stored in memory, these are removed: `metadata.managedFields`, `spec.job.script`, and all annotations except `alert-starts-at`, `alert-resolved-at` and `resume-request`. The last one is needed for the state "Being checked". **The annotation `kubectl.kubernetes.io/last-applied-configuration` can contain the whole script,** so removing only the field is not enough. The same stripping happens in the informer cache, so the full object is not kept there either.
- Rules such as "active" come from `internal/rules`. They must not be written a second time.
- **The names of all reasons move to `api/v1alpha1`,** with one list for each group above. Most are private to `internal/controller` today, which the UI must not import. `internal/controller` and `internal/rules` then use these names too, including `rules.IsActive`, which compares plain text today. Their values must not change.
- The history is what the cluster stores, 7 days by default. The pages say so.

### State of the controller

Every 10 seconds, the service reads the leader election Lease `bookrunner-controller` in the system namespace.

| Lease | Shown as |
|---|---|
| `renewTime` is at most 30 seconds old | Running |
| Older, no holder, or no Lease | Not responding, with the last time |
| It could not be read | Unknown |

The controller renews it every few seconds. This shows only the controller. The state of the trigger service is not shown, because the UI has no reliable way to see it.

### If the API server cannot be reached

The service keeps running and shows the last data. If the Lease could not be read for 30 seconds, a watch has kept failing for 30 seconds, or a short API check has failed for 30 seconds, every page has a clear notice: "Data may be out of date. Last update 22:14:05." Watch errors stay visible until 90 seconds have passed without one. Events and a successful list do not clear them. Each API check has a 5-second timeout.

### Updating the pages

- A small script loads the current URL again every 10 seconds and replaces the controller state, the out-of-date notice and the main part of the page. The filter form is not part of it, so that nothing changes while someone is typing. It keeps the scroll position, and stops while the browser tab is hidden.
- If a request fails, or the answer is not a Bookrunner page, it shows a notice and keeps trying.
- Without JavaScript, all pages, links and filters work. Only the updates and the local times are missing.

## Access

### Permissions

The service account `bookrunner-ui` has two Roles:

```yaml
# In namespaces.runbooks
- apiGroups: ["bookrunner.github.io"]
  resources: ["runbooks", "runbookexecutions"]
  verbs: ["get", "list", "watch"]

# In namespaces.system
- apiGroups: ["coordination.k8s.io"]
  resources: ["leases"]
  resourceNames: ["bookrunner-controller"]
  verbs: ["get"]
```

It has no ClusterRole, and no access to Secrets, ConfigMaps, pods or logs. The script text and output are therefore not available to a mistake in the UI, except for the script in the Runbook, which is removed as described above.

### Who can open it

**The UI has no login. It must not be reachable without one in front of it.** It shows namespaces, workload names, parameters, user names and script messages of all teams.

- The chart does not create an Ingress or a Route.
- A NetworkPolicy closes port 8080 by default. `ui.networkPolicy.from` lists who may connect, in the normal format for `from`.
- **If the list is empty, the rule for port 8080 must be left out completely.** In Kubernetes, a rule with an empty or missing `from` allows everyone. Copying the empty default into the policy would open the UI to the whole cluster.
- Port 8081 is open to all, as for the other services. It shows only whether the service works.
- With an empty list, only `kubectl port-forward` works. This is enough for a first test.
- **Recommended:** a proxy that uses the company's single sign-on, such as oauth2-proxy, is the only allowed client, and forwards to `http://bookrunner-ui.<system namespace>.svc:8080`. The documentation has a complete example, including the NetworkPolicy.
- Some cluster networks do not enforce NetworkPolicies. There, everyone in the cluster can open the UI. The documentation must say this.

### Web security

- Only `GET` and `HEAD` are allowed. Everything else gets 405.
- **Every value is untrusted,** above all the script's message. Pages use `html/template`, and nothing may be marked as safe HTML. Messages are shown as plain text with line breaks. Links in them are not clickable.
- No cookies, and nothing is loaded from other servers. The UI therefore also works in clusters without internet access.

| Header | Value |
|---|---|
| `Content-Security-Policy` | `default-src 'none'; style-src 'self'; script-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'` |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `same-origin` |
| `Cache-Control` | `no-store`, also for the style and script, so that an upgrade never mixes versions |

- The server has limits for the size of headers and the time of reading and writing.
- Errors are logged without query parameters. The page shows only a general text.

## Service and chart

| Item | Value |
|---|---|
| Program | `cmd/ui`, with the code in `internal/ui` |
| Image | `ghcr.io/bookrunner/ui`, built by `Dockerfile.ui` like the controller |
| Service | `bookrunner-ui` in the system namespace, type `ClusterIP`, port 8080 only |
| Port 8080 | Pages |
| Port 8081 | `/healthz`, and `/readyz`, which passes when the first data is loaded |
| Flags | `--runbooks-namespace`, `--system-namespace`, `--cluster-name`, `--max-concurrent-executions` |

```yaml
# values.yaml
ui:
  enabled: false
  image: ui
  tag: dev
  replicas: 1
  resources: {}
  networkPolicy:
    from: []
```

- **Off by default.** With `enabled: true`, the chart creates a Deployment, a Service, a service account, two Roles with their RoleBindings, and a NetworkPolicy. Otherwise, it creates none of them.
- `controller.clusterName` and `controller.maxConcurrentExecutions` are used for the flags. Both values already exist.
- Pod settings and security context are the same as for the other services.
- `/readyz` keeps passing when the API server is not reachable later. Otherwise the notice about old data would never be seen.
- `internal/ui` may import `api` and `internal/rules`, but not the controller, the trigger service or `internal/notify`. They must not import it either. `depguard` and `internal/isolation_test.go` check this.
- There are no new Go dependencies, and no Node.js in the build.

## Later phases

Nothing here is planned. It shows that phase 1 does not block it.

| Step | What it needs |
|---|---|
| Script output | F4, and a decision who may see application logs |
| Different views for teams | The user name and groups from the proxy, and a rule that maps them to namespaces or owners |
| Approve, resume or start a run | The real identity of the user. The UI must not use its own account for this, because `requestedBy` and `decidedBy` would then be wrong |
| Longer history, several clusters | A database that is filled from the F3 webhook |

The second and third step are a different kind of tool, because the UI then becomes part of the access control.

## Failure cases

| Case | Result |
|---|---|
| The UI is down | No effect on alerts, runs or the controller |
| Several thousand executions are stored | Lists stay usable, because they are filtered in memory and paged |
| An execution is deleted while its page is open | The next update shows the 404 text |
| An object has values that the UI does not know, for example after an upgrade | They are shown as they are |
| The Runbook of an execution was deleted | The execution is still shown. The link to the Runbook leads to a 404 page |

## Changes to other files

**`contracts.md`,** together with the code:

| Section | Change |
|---|---|
| 1, debug UI (Q17) | Replace with: there is an optional read-only UI, see the new section |
| New section | Web UI: data, access and headers |
| 15, names | Add the service account, Service, ports, paths, image and Roles |

**Others**

- `development-plan.md`: remove the debug UI from "Not in the first release"
- `Makefile`: `chart-lint` also renders the chart with `ui.enabled=true`, with an empty and a filled `ui.networkPolicy.from`
- `test/e2e/e2e.sh`: builds and loads `ghcr.io/bookrunner/ui`, installs with `ui.enabled=true`, and opens the UI with `kubectl port-forward`
- `CLAUDE.md`: the third service, its rules for imports, and its image
- `README.md`: how to try it with `kubectl port-forward`, how to put it behind oauth2-proxy, and who can see what

## Done when

**Pages**

- [ ] Every page works with no data, with one object and with 5,000 executions. With 5,000, a list takes less than 500 ms on the server
- [ ] Every filter works alone and together with others. The link to any page of a list gives the same filters and page
- [ ] Each row of the input table has a test
- [ ] Every number in "Last 24 hours" is the same as the number of rows behind its link
- [ ] An execution without a phase is shown, and found with `phase=Pending`
- [ ] Every value in the lists of phases, reasons and outcomes has a sentence
- [ ] The number of active executions is the same as `bookrunner_executions_active`
- [ ] The clear rate leaves out `AlreadyResolved`, and shows no percentage below 5 results
- [ ] Each runbook state is shown, and the order of the table is respected. A resume request that is not processed yet shows "Being checked"
- [ ] A deleted or unknown execution, runbook or path gives a 404 page
- [ ] A new run appears without loading the page again

**State**

- [ ] The controller is shown as not responding within 45 seconds after it stops
- [ ] Without the API server, the pages show the last data and the notice

**Security**

- [ ] A message with `<script>`, and one with an HTML link, is shown as text
- [ ] `POST`, `PUT`, `PATCH` and `DELETE` get 405 on every path
- [ ] All pages have the headers above, and no page loads anything from another server
- [ ] The script text appears on no page, also not for a Runbook that was created with `kubectl apply`
- [ ] With the real service account, reading Secrets, ConfigMaps and pods, and changing anything, is refused
- [ ] The chart creates no Ingress
- [ ] With default values, the rendered NetworkPolicy has no rule that covers port 8080, and no rule without ports. With a filled list, port 8080 has exactly this list

**Chart and end to end**

- [ ] With `ui.enabled: false`, the rendered chart has no UI object
- [ ] It works with other names for both namespaces, and with one shared namespace
- [ ] In the kind test, the pod becomes ready, and the UI shows the execution that the test alert started, and its outcome
