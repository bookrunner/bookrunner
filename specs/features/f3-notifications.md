# F3: Notifications

**Status:** proposal, revised after review on 30 December 2026 · **Size:** M · **Needs:** F1 and F2, which are implemented

This file is complete on its own. Rules that it does not mention stay as they are in `contracts.md`.

## Problem

On-call engineers must open `kubectl` to see that a runbook ran. People do not trust automation that acts without telling them. Teams use different tools, so Bookrunner cannot decide where and how to show this.

## Goals

- Post every event as JSON to any URL. The receiver decides what to do with it
- Give the receiver everything it needs, without access to the cluster
- Send readable messages to Slack directly, because it is common
- Never delay or change a run

## Not included

- A user interface, see "Building a UI on this"
- Built-in support for other chat tools, such as Teams or email. They can be connected through the webhook
- Custom message templates, and buttons or commands in Slack
- An event when a run starts. It would write to an execution that is still running
- Changes to alerts or silences in Alertmanager

## Overview

1. A configuration file lists receivers, and optionally rules.
2. For each receiver, the leading controller has one loop. Every 5 seconds, it looks for events that this receiver has not got yet.
3. It sends them and records this in the status of the Runbook or execution.

What is still to be sent is always worked out from the stored objects. There is no queue that a restart could lose.

## Configuration

The ConfigMap `bookrunner-notifications` in the system namespace has the key `notifications.yaml`. Like the routes, it is deployed from the `runbooks` repository and is not part of the chart.

**The smallest configuration** sends everything to one URL:

```yaml
version: v1alpha1
receivers:
  - name: portal
    type: webhook
    url: https://portal.example.com/hooks/bookrunner
```

**With rules:**

```yaml
version: v1alpha1
receivers:
  - name: portal
    type: webhook
    url: https://portal.example.com/hooks/bookrunner
  - name: platform-slack
    type: slack
rules:
  - receivers: [portal]
  - match: { owner: platform }
    events: [finished, outcome, paused, resumed]
    phases: [Succeeded, Failed, Rejected]
    receivers: [platform-slack]
```

`version` must be `v1alpha1`. Otherwise the file is invalid.

### Receivers

| Field | Rule |
|---|---|
| `name` | Required and unique. Lowercase letters, digits and `-`, up to 40 characters. Up to 20 receivers |
| `type` | `webhook` or `slack` |
| `url` | Optional, only for `webhook`. If it is missing, the URL comes from the Secret. For `slack` it is an error, because a Slack URL is a credential |
| `allowHTTP` | Optional, only for `webhook`, default `false`. Allows `http://`, for example for a service in the same cluster. A Slack URL must always use `https://` |
| `proxyUrl` | Optional. Used for this receiver only |

The Secret `bookrunner-notification-secrets` in the system namespace holds everything confidential. All keys are optional, except the URL of a receiver without `url`:

| Key | Use |
|---|---|
| `<receiver>` | URL |
| `<receiver>.token` | Sent as `Authorization: Bearer <token>`. Only for `webhook` |
| `<receiver>.hmac` | Key for the signature. Only for `webhook` |

The ConfigMap can also have the key `ca.crt` with additional CA certificates, for servers with an internal CA. They are added to those of the image.

### Rules

| Field | Rule |
|---|---|
| `match` | `owner`, `runbook` and `mode`, compared exactly. All must be equal. Empty or missing matches everything. This differs from routes, because a notification cannot start anything |
| `events` | Default: all |
| `phases` | Default: all final phases. Applies only to `finished` |
| `receivers` | Required |

- **Without `rules`, every receiver gets every event.**
- Every matching rule applies. A receiver still gets each event only once.
- `owner` comes from the current Runbook. `mode` comes from `status.resolved.mode`, or for Runbook events from `policy.mode`. If a value does not exist, for example because the Runbook was deleted or the run was rejected, a rule that needs it does not match.

### Loading

- Both are mounted into the controller as optional volumes, at `/etc/bookrunner/notifications` and `/etc/bookrunner/notification-secrets`. The controller gets no access to Secrets through the API.
- **Without the ConfigMap, notifications are off.** They start when it appears, without a restart.
- The content is compared every 10 seconds. The modification time is not reliable for mounted ConfigMaps.
- URLs, tokens and keys are read again for every request, so they can be changed at any time. Spaces and line breaks at the ends are removed.
- A changed `ca.crt` is used from the next request after the comparison. If it contains no valid certificate, the configuration is invalid.
- A URL from the Secret that is not allowed, for example `http://` without `allowHTTP`, counts as a failed attempt. A `url` in the file that is not allowed makes the file invalid.
- Unknown fields, duplicate names, unknown receivers, events or phases make the file invalid. At startup, notifications are then off. Later, the last valid version stays in use. The controller keeps running in both cases.

### Helm values

`controller.clusterName`, default empty, becomes the controller flag `--cluster-name`. It appears in every message, so one receiver can serve several clusters. If it is empty, JSON has no `cluster`, and Slack messages have no `[…]` at the start. It is not in the configuration file, because that file is the same in all clusters.

## Events

| Event | About | Exists when | Time of the event |
|---|---|---|---|
| `finished` | Execution | The phase is final and the finalizer is gone | `finishedAt` |
| `outcome` | Execution | `status.outcome` is set | `outcome.decidedAt` |
| `paused` | Runbook | `Paused` is `True` | `lastTransitionTime` |
| `resumed` | Runbook | `Paused` is `False`, and this receiver got the `paused` message before it | `lastTransitionTime` |

- **`finished` waits for the finalizer,** so that the message is sent after the access is removed, and recording it cannot get in the way of the end sequence.
- **`outcome` waits only while `finished` is due** for the same receiver. As soon as `finished` was sent, dropped or ignored as too old, or if no rule sends it to this receiver, `outcome` can be sent. This matters because `outcome` can be decided more than 1 hour after the run.
- **`resumed` depends on `paused`,** because `Paused=False` with reason `SpecChanged` also occurs on runbooks that were never paused.

F5 adds `approvalRequested`.

### When an event is due

The **age** of an event is always measured from its time in the table above. It does not matter when the controller saw it first, how often it was tried, or whether the receiver asked for a delay.

An event is due for a receiver if a rule sends it to this receiver, it is not recorded as sent or dropped, and its age is at most **1 hour**.

When an event that is not recorded gets older than 1 hour, it depends on whether this loop has seen it as due before:

| Seen as due before | Result |
|---|---|
| Yes. It was tried or waiting, but could not be delivered in time | Recorded as `Dropped` and counted |
| No. It was already too old when the loop first saw it | Ignored. It is not sent, recorded or counted |

- Without this difference, an upgrade would record thousands of old executions as dropped.
- The loop checks this in every round, also while it waits after a failure. A request that was started in time and succeeds is recorded as `Sent`.
- What was seen is kept in memory only. After a restart, an event that is already too old is ignored and not counted.

| Case | Result |
|---|---|
| The controller was down for less than 1 hour | Everything is sent afterwards |
| The controller was down for longer | Older events are ignored |
| First use, or a new receiver | It gets the events of the last hour |
| The configuration changes | Events that are not sent yet follow the new rules |
| The object is deleted before the event is sent | The event is lost |

## Recording

```yaml
# RunbookExecution
status:
  notifications:                      # new, by receiver
    portal:
      finished: Sent                  # Sent or Dropped
      outcome: Sent

# Runbook
status:
  notifications:
    portal:
      paused: { transitionTime: "2027-01-12T04:00:00Z", result: Sent }
      resumed: { transitionTime: "2027-01-12T05:10:00Z", result: Sent }
```

- **It is a map by receiver and event,** not a list. Several loops write at the same time, and a merge patch would replace a whole list.
- The controller writes it with a merge patch on the status that contains only its own entry, and without a resource version.
- **Other updates by the controller** can then fail with a conflict, because the object has changed. The existing code already handles this without losing data: it updates with the resource version it has read, and starts again after a conflict. This must stay so. No status may be written without a resource version, except for the patch above.
- **Side effects must come after the write.** Today, the Runbook controller writes the `paused` and `resumed` events and audit lines before the status. After a conflict they are written twice. `writeEvaluation` has the same problem with its metrics. Both must be changed first, because F3 makes conflicts more likely.
- **Old CRDs:** the API server silently removes `notifications` if the CRDs were not upgraded. The controller must check that the object returned by the patch contains the entry. If not, it logs an error, sets `bookrunner_notifications_config_valid` to 0, and that loop sends nothing more. It repeats the patch every 60 seconds, and continues when the entry is stored.
- For Runbooks, the time is compared with the condition's `lastTransitionTime`. A new pause is therefore a new event. `resumed` is due only if the last `paused` entry is `Sent`, and there is no `resumed` entry with a later or equal time.
- If the patch fails, the loop remembers in memory that the message was sent, and repeats only the patch. It must use the same memory until its cache shows the entry.

**Messages are delivered at least once.** If the controller stops between sending and recording, or during a change of leader, a message can arrive twice. Receivers can recognise this by `id`.

## Delivery

One loop per receiver means that a receiver that is slow or down cannot delay another.

In each round, the loop sorts the due events by number of failed attempts, then by time, and sends them one after another.

| Response | Action |
|---|---|
| 2xx | Recorded as `Sent`. The body is ignored |
| 400, 413 or 422 | Recorded as `Dropped`. The receiver refuses this message, so repeating it does not help |
| Anything else: 3xx, 401, 403, 404, 429, 5xx, timeout, network or TLS error, missing or invalid URL | Tried again |

- **After a failure,** the round ends. The loop waits 1 second, then twice as long each time, up to 60 seconds. A success resets this. `Retry-After` is respected, up to 5 minutes.
- **The message that failed goes to the end of the next round.** One message that always fails therefore does not block the others.
- **After 1 hour,** the event is recorded as `Dropped`, see "When an event is due". A delay from `Retry-After` does not extend this.
- 401, 403 and 404 are tried again, because they usually come from a wrong setting that someone can fix.
- The timeout is 10 seconds for the whole request. Redirects are not followed.
- `HTTPS_PROXY` and similar variables must not be used, only `proxyUrl`. The variables would also send the controller's Kubernetes requests through the proxy.

## Webhook

`POST` with `Content-Type: application/json`. One request per event, also during a storm. There is no grouping, so the receiver can decide.

| Header | Value |
|---|---|
| `X-Bookrunner-Event` | The event |
| `X-Bookrunner-Id` | The same as `id` |
| `Authorization` | `Bearer <token>`, if there is one |
| `X-Bookrunner-Signature` | `sha256=<hex>`, the HMAC-SHA256 of the exact body, if there is a key |

### Execution events

```json
{
  "version": "v1",
  "id": "3f0c5a52-0d6e-4c55-9d0e-0b6a5a1f7f11-outcome",
  "event": "outcome",
  "eventTime": "2027-01-12T03:14:41Z",
  "sentAt": "2027-01-12T03:14:43Z",
  "cluster": "prod-1",
  "runbook": { "name": "restart-workload", "owner": "platform", "generation": 7 },
  "execution": {
    "name": "restart-workload-91be24aa03d1",
    "uid": "3f0c5a52-0d6e-4c55-9d0e-0b6a5a1f7f11",
    "phase": "Succeeded",
    "reason": "Completed",
    "message": "Restarted api, 3 of 3 replicas ready",
    "exitCode": 0,
    "mode": "Auto",
    "target": { "namespace": "payments", "kind": "Deployment", "name": "api" },
    "params": { "RB_NAMESPACE": "payments", "RB_NAME": "api" },
    "source": "alertmanager",
    "requestedBy": "system:serviceaccount:bookrunner-system:bookrunner-trigger",
    "correlationId": "b1946ac92492d234",
    "createdAt": "2027-01-12T03:11:59Z",
    "startedAt": "2027-01-12T03:12:01Z",
    "finishedAt": "2027-01-12T03:12:15Z",
    "outcome": { "result": "Resolved", "alertResolvedAt": "2027-01-12T03:14:40Z" }
  }
}
```

### Runbook events

```json
{
  "version": "v1",
  "id": "8d2b7c1e-55a0-4c0e-8a53-6f0c1b9d2e47-paused-2027-01-12T04:00:00Z",
  "event": "paused",
  "eventTime": "2027-01-12T04:00:00Z",
  "sentAt": "2027-01-12T04:00:03Z",
  "cluster": "prod-1",
  "runbook": {
    "name": "restart-workload",
    "owner": "platform",
    "generation": 7,
    "paused": true,
    "reason": "ConsecutiveFailures",
    "message": "paused after consecutive failures: [run-a run-b run-c]"
  }
}
```

### Rules for the format

- **Every message has the complete current state** of the execution or Runbook, not only what changed. It is built from the current object for each attempt. A receiver can store it by `cluster` and `execution.uid`, and replace what it had if `sentAt` is newer.
- `id` identifies the event, and stays the same if it is sent again. It is the UID and the event. Runbook events also have the time, because they can happen again.
- Fields without a value are left out. For example, a rejected run has no `mode`, `target` or `startedAt`.
- `params` comes from `status.resolved`, including defaults. If the run has none there, it comes from `spec.params`. A rejected run therefore still shows what it was meant for.
- `runbook.generation` is the one that ran. For runs without `status.resolved`, it is left out.
- Times are RFC 3339 in UTC.
- **Within `v1`, fields can be added, but not removed or changed.** Receivers must ignore fields and events they do not know.
- The format is published as a JSON Schema in `docs/notification-v1.schema.json`, with one example for each event.

### Checking the signature

With the key `example-key`, this body

```text
{"version":"v1","event":"finished","id":"3f0c5a52-0d6e-4c55-9d0e-0b6a5a1f7f11-finished"}
```

gives

```text
sha256=c701782fc47015e0e026a4dcd8d73535e3bc387ee63a1d81de1bf2bf5fd12311
```

The receiver must calculate it from the bytes it received, before parsing them, and compare in constant time.

## Slack

It sends `{"text": "..."}` to an incoming webhook. `unfurl_links` and `unfurl_media` are `false`.

### Text

`<run>` is `<runbook> on <kind> <namespace>/<name>`. If the target is not known, it is `<runbook> with <parameters>`, for example `restart-workload with RB_NAME=api, RB_NAMESPACE=payments`. Without parameters, it is only the runbook. Parameters are sorted by name, and values over 100 characters are cut.

`<info>` is the mode and the duration in brackets, for example `(Auto, 14s)`. What is not known is left out, and without both there are no brackets. The duration is `finishedAt` minus `startedAt` in whole seconds, written like `14s`, `2m25s` or `1h0m5s`.

| Event | First line |
|---|---|
| `finished`, `Succeeded` | `Succeeded: <run> <info>` |
| `finished`, `Skipped` | `Nothing to do: <run> <info>` |
| `finished`, `Failed`, with an exit code | `Failed: <run> <info>. <reason>, exit code <code>` |
| `finished`, `Failed`, without one | `Failed: <run> <info>. <reason>` |
| `finished`, `Rejected` | `Rejected: <run>. <reason>` |
| `finished`, `Expired` | `Expired: <run>. <reason>` |
| Several `Rejected` | `<n> runs of <runbook> rejected: <reason>` |
| Several `Expired` | `<n> runs of <runbook> expired: <reason>` |
| `outcome`, `Resolved`, cleared after `finishedAt` | `Alert cleared <time> after <run>` |
| `outcome`, `Resolved`, cleared at or before `finishedAt` | `Alert cleared during <run>` |
| `outcome`, `NotResolved` | `Alert did not clear within <resolveWithin> after <run>` |
| `outcome`, `AlreadyResolved` | `Alert had already cleared before <run>` |
| `paused` | `Paused: <runbook>. Owner: <owner>` |
| `resumed`, reason `SpecChanged` | `Resumed: <runbook>, because it was changed` |
| `resumed`, reason `Resumed` | `Resumed: <runbook>, on request` |

- `[<cluster>] ` comes first, if there is a cluster name.
- `finished` for one run, and `paused`, have the object's `message` on the lines after it, if there is one. Groups and other events do not.

```text
[prod-1] Succeeded: restart-workload on Deployment payments/api (Auto, 14s)
Restarted api, 3 of 3 replicas ready

[prod-1] Failed: restart-workload on Deployment payments/api (Auto, 5m0s). Timeout
the Job deadline passed after the script started

[prod-1] Failed: restart-workload on Deployment payments/api (Auto). ImagePullFailed
the image could not be pulled

[prod-1] Rejected: restart-workload with RB_NAME=api, RB_NAMESPACE=payments. LimitReached
the run limit for this runbook and target is reached

[prod-1] 180 runs of restart-workload rejected: TotalLimitReached

[prod-1] Alert cleared 2m25s after restart-workload on Deployment payments/api
```

### Sending

- **At most one message per second,** which is Slack's limit for incoming webhooks.
- **`Rejected` and `Expired` are grouped** by phase, runbook and reason. A group is sent when its oldest due event is 5 minutes old, and then contains all that are due. Every execution in it is recorded. Because this uses the stored times, a restart does not lose or split a group.
- A group of one uses the line for a single run. Everything else is sent at once.
- **Each event in a group gets too old on its own.** Only that event is dropped, and the others stay in the group. Dropping the whole group with its oldest event would lose messages that are only minutes old.
- If a group is refused with 400, 413 or 422, all its events are dropped.
- **Script output cannot trigger mentions.** In every value, `&`, `<` and `>` are replaced by `&amp;`, `&lt;` and `&gt;`. After that, `message` is cut to 3,000 characters, but not in the middle of such a replacement.

## Security

- **URLs, tokens and keys must never appear in logs, metrics, events or status.** Go's HTTP errors contain the full URL, so the controller must log only the inner error of `url.Error`, the receiver name and the status code. Response bodies are not logged.
- A `webhook` URL with a user name or password in it is refused.
- A receiver gets the message and parameters of each run. Scripts must not write secrets there. This is already required for the audit log.
- Whoever can change the ConfigMap can send run data to any address the controller can reach. It must be protected like the routes.
- The NetworkPolicy of the controller does not limit outgoing traffic, so nothing changes there.

## Code

- `internal/notify` contains the configuration, the rules, the formats and the loops. It must not import `internal/controller`, `internal/trigger` or their commands, and only `cmd/controller` may import it. `depguard` checks both.
- It is added to the manager as a runnable that needs leader election.
- It reads Runbooks and executions from the cache. It has its own HTTP client.
- The controller's Role already allows everything it needs.

## Metrics and alerts

| Metric | Type | Labels |
|---|---|---|
| `bookrunner_notifications_total` | Counter. `sent` and `dropped` count events, `failed` counts attempts | `receiver`, `event`, `result` |
| `bookrunner_notifications_oldest_pending_seconds` | Gauge, age of the oldest due event, or 0 | `receiver` |
| `bookrunner_notifications_config_valid` | Gauge, 1 or 0. Not reported if there is no configuration | none |

| Alert | Condition |
|---|---|
| `BookrunnerNotificationsDelayed` | `max by (receiver) (bookrunner_notifications_oldest_pending_seconds) > 600` for 5 minutes |
| `BookrunnerNotificationsDropped` | `sum by (receiver) (increase(bookrunner_notifications_total{result="dropped"}[15m])) > 0` |
| `BookrunnerNotificationsInvalid` | `bookrunner_notifications_config_valid == 0` for 5 minutes |

- All three carry `bookrunner_internal: "true"`. They go through Alertmanager, so they arrive even if this feature is broken.
- When a configuration is loaded, the `dropped` series of each receiver and event is set to 0.
- Series of receivers that were removed from the configuration are deleted.
- Only the leader reports these metrics.

## Building a UI on this

A UI is not part of this feature. [F8](f8-web-ui.md) is a simple one that reads the Kubernetes API. Other tools can use either way:

| | From the webhook | From the Kubernetes API |
|---|---|---|
| Shows | Finished runs, outcomes, paused runbooks | Also waiting and running executions, and all runbooks |
| History | As long as the UI stores it | As long as the retention, 7 days by default |
| Several clusters | Yes, through `cluster` | One connection for each cluster |
| Needs | A database | Read access to one namespace |

The webhook is not a complete record. Events can be lost if the receiver is down for more than 1 hour. A tool that must show everything should read the Kubernetes API as well.

## Failure cases

| Case | Result |
|---|---|
| A receiver is down for 10 minutes | It gets everything afterwards. Runs and other receivers are not affected |
| A receiver is down for longer than 1 hour | Each event is `Dropped` when it is 1 hour old, and both alerts are sent |
| The Secret or a key is missing | Treated like a failed attempt, so sending starts when it is added |
| A receiver is renamed | It counts as a new one and gets the events of the last hour |
| A run is deleted within seconds of ending | Its message can be lost |

## Changes to other files

**`contracts.md`,** together with the code:

| Section | Change |
|---|---|
| New section | Notifications: configuration, events, delivery, format |
| 3, what is recorded | Add `status.notifications` |
| 6, Runbook status | Add `status.notifications` |
| 15, names | Add the ConfigMap, the Secret, their keys and paths, the headers, metrics and alerts |

**Chart:** two optional volumes, `controller.clusterName`, and the three alerts in both places where alerts are defined.

**Release notes:** the CRDs must be upgraded before the controller. Existing installations send nothing until the ConfigMap exists.

**README:** how to connect a webhook and Slack, how to check the signature, and that a new receiver gets the events of the last hour.

## Done when

**Configuration**

- [ ] Without the ConfigMap, nothing is sent, and everything else works as before
- [ ] The smallest configuration sends every event to one URL
- [ ] Adding, changing and removing the ConfigMap works without a restart
- [ ] An invalid file keeps the last valid version, or turns notifications off at startup, and sets the metric
- [ ] A missing or other `version`, a `slack` receiver with `url`, and an `http://` URL without `allowHTTP` are refused. An `http://` Slack URL is never used
- [ ] A server with a certificate from `ca.crt` is accepted

**Delivery**

- [ ] A finished run and its outcome are each sent once to every matching receiver, in this order
- [ ] A receiver that is down for 10 minutes gets everything afterwards. A second receiver gets its messages at once
- [ ] A restart, at any point, loses no event younger than 1 hour
- [ ] A message that always gets 500 does not block the others. One that gets 400 is dropped at once
- [ ] Two receivers that finish at the same time are both recorded
- [ ] Recording a message at the same time as another status update loses neither. Pausing still writes one event and one audit line
- [ ] With a receiver that is down for 2 hours, each event is recorded as `Dropped` when it is 1 hour old, also during a `Retry-After`, and both alerts would fire
- [ ] Events that were already older than 1 hour when first seen are neither sent, recorded nor counted
- [ ] With `resolveWithin: 2h`, `NotResolved` is sent even though `finished` is too old
- [ ] With CRDs that have no `notifications`, each receiver gets at most one message, and the metric shows the problem
- [ ] Pausing and resuming twice sends four messages. Changing a runbook that was never paused sends none

**Format**

- [ ] Every message matches the published JSON Schema, for all phases
- [ ] The documented signature example is a test
- [ ] 180 rejected runs give 180 webhook requests, and one Slack message, also with a restart in between
- [ ] There is a test for every line of the Slack table, with and without cluster name, target and duration
- [ ] In a Slack group, an event that gets too old is dropped alone
- [ ] Slack gets at most one message per second
- [ ] A script message with `<!channel>` mentions nobody

**Security**

- [ ] With a receiver that cannot be reached, its URL, token and key do not appear in logs, metrics, events or status
- [ ] A redirect is not followed
- [ ] `HTTPS_PROXY` has no effect on notifications

**End to end**

- [ ] In the kind test, a small HTTP server in the cluster, configured with `allowHTTP: true`, receives the events of a run, including its outcome
