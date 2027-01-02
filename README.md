# Bookrunner

Bookrunner runs reviewed runbooks in Kubernetes, starting with those triggered by alerts.

Exact behaviour is defined in [`specs/contracts.md`](specs/contracts.md). Implementation choices made while finishing the MVP are listed in [`specs/assumptions-mvp.md`](specs/assumptions-mvp.md).

## Requirements

- Go 1.27.5
- Kubernetes 1.30 or later
- Helm 3
- For the end-to-end test: Docker, `kind`, and a cluster that can pull or load the local images

## Develop

```bash
make test
make lint
make chart-lint
```

`make test` uses `envtest`. It does not start Jobs. The kind test is separate:

```bash
make e2e
```

## Install

CRDs and services are separate charts. Routes and the webhook token are not part of the chart.

```bash
helm upgrade --install bookrunner-crds charts/bookrunner-crds
helm upgrade --install bookrunner charts/bookrunner
kubectl -n bookrunner-system create secret generic bookrunner-webhook-token --from-literal=token=...
kubectl apply -f routes-configmap.yaml
```

The chart creates the `runbooks` and `bookrunner-system` namespaces. Create the token Secret and routes ConfigMap after that install, once `bookrunner-system` exists. The trigger starts after those two objects are present.

If the cluster has the Prometheus Operator CRDs, the chart also installs a `PrometheusRule` and `ServiceMonitor`s. Set `prometheus.labels` to the labels kube-prometheus-stack selects, for example `release: kube-prometheus-stack`.

To send alerts to the trigger without editing the Alertmanager's own configuration, enable the optional `AlertmanagerConfig`:

```bash
helm upgrade --install bookrunner charts/bookrunner --set alertmanagerConfig.enabled=true --set 'alertmanagerConfig.alerts={KubeJobFailed}'
```

It sends the listed alerts to the trigger and keeps routing them to the other receivers (`continue: true`). The Alertmanager must pick it up from the chart's namespace and must not add a namespace matcher to it: with the default `alertmanagerConfigMatcherStrategy` (`OnNamespace`) the route only matches alerts of that namespace, so set the strategy to `None` and check the route in `/api/v2/status`.

The webhook receiver must have `send_resolved: true`, which is the default. Without it, every outcome is `NotResolved` and no waiting run is cancelled. `group_interval` must stay clearly below 10 minutes. The chart's `AlertmanagerConfig` sets it to 1 minute.

For a runbook in `Auto` with a good clear rate, the pager can wait:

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

If the alert clears within 5 minutes, nobody is paged. `group_by: ['...']` puts each alert in its own group. The cost is that every page for this alert comes 5 minutes later.

To send notifications, create ConfigMap `bookrunner-notifications` in the system namespace. Without it, nothing is sent.

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: bookrunner-notifications
  namespace: bookrunner-system
data:
  notifications.yaml: |
    version: v1alpha1
    receivers:
      - name: portal
        type: webhook
        url: https://portal.example.com/hooks/bookrunner
      - name: platform-slack
        type: slack
```

A Slack URL, and a webhook URL that should stay secret, go in Secret `bookrunner-notification-secrets` under the receiver name. A new receiver gets the events of the last hour.

If the webhook has an HMAC key, check `X-Bookrunner-Signature` as `sha256=` plus the hex HMAC-SHA256 of the exact body. With key `example-key`, body `{"version":"v1","event":"finished","id":"3f0c5a52-0d6e-4c55-9d0e-0b6a5a1f7f11-finished"}` gives `sha256=c701782fc47015e0e026a4dcd8d73535e3bc387ee63a1d81de1bf2bf5fd12311`.

## Release notes

- All runbooks get `resolveWithin: 15m`.
- Alert runs that have not started are now cancelled when their alert clears. This cannot be turned off.
- The CRDs must be upgraded before the services.
- Alertmanager must send resolved alerts.
- Existing installations send no notifications until ConfigMap `bookrunner-notifications` exists.

Sample runbooks and executions are in `specs/sample-runbooks.yaml` and `specs/sample-executions.yaml`. On kind, `requestedBy` is `kubernetes-admin`. Check the local user with `kubectl auth whoami`.

To see which runbook an alert would start, without creating an execution:

```bash
TOKEN="$(kubectl -n bookrunner-system get secret bookrunner-webhook-token -o jsonpath='{.data.token}' | base64 -d)"
NOW="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
kubectl -n bookrunner-system port-forward svc/bookrunner-trigger 18080:8080
curl -sS -X POST "http://127.0.0.1:18080/explain/alertmanager" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d "{\"alerts\":[{\"status\":\"firing\",\"fingerprint\":\"route-test-1\",\"startsAt\":\"$NOW\",\"labels\":{\"alertname\":\"BookrunnerTest\",\"namespace\":\"default\"}}]}"
```

The response shows the matched route, runbook, filled parameters and execution name. It does not check whether the controller would later accept the execution.

## Web UI

The UI is off by default. It has no login. Everyone who can open it sees every run and runbook, including namespaces, workload names, parameters, user names and script messages. Put a login in front of it before anyone else can reach it.

```bash
helm upgrade --install bookrunner charts/bookrunner --set ui.enabled=true
kubectl -n bookrunner-system port-forward svc/bookrunner-ui 18081:8080
```

Then open `http://127.0.0.1:18081`. With the default empty `ui.networkPolicy.from`, only port-forward works. Some cluster networks do not enforce NetworkPolicies; there, everyone in the cluster can open the UI.

The recommended setup is a proxy with the company's single sign-on, such as oauth2-proxy, as the only allowed client:

```yaml
ui:
  enabled: true
  networkPolicy:
    from:
      - podSelector:
          matchLabels:
            app: oauth2-proxy
```

The proxy forwards to `http://bookrunner-ui.bookrunner-system.svc:8080`. Allow that proxy in the NetworkPolicy, and keep the UI Service off any Ingress of its own.

Images are named `ghcr.io/bookrunner/controller`, `ghcr.io/bookrunner/trigger`, `ghcr.io/bookrunner/ui` and `ghcr.io/bookrunner/runbook-tools`. Until those packages are published and made public, build and load them locally.

## License

Apache License 2.0. See [LICENSE](LICENSE).
