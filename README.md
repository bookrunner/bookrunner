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
kubectl -n bookrunner-system create secret generic bookrunner-webhook-token --from-literal=token=...
kubectl apply -f routes-configmap.yaml
helm upgrade --install bookrunner charts/bookrunner
```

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

Images are named `ghcr.io/bookrunner/controller`, `ghcr.io/bookrunner/trigger` and `ghcr.io/bookrunner/runbook-tools`. Until those packages are published and made public, build and load them locally.

## License

Apache License 2.0. See [LICENSE](LICENSE).
