#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CLUSTER="${KIND_CLUSTER:-bookrunner-e2e}"
IMAGE_TAG="${IMAGE_TAG:-dev}"
CONTEXT="kind-${CLUSTER}"

cleanup() {
  if [[ "${KEEP_CLUSTER:-}" != "1" ]]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

if ! kind get clusters | grep -qx "$CLUSTER"; then
  kind create cluster --name "$CLUSTER" --wait 2m
fi
kubectl cluster-info --context "$CONTEXT" >/dev/null
kubectl config use-context "$CONTEXT" >/dev/null

docker build -f "$ROOT/Dockerfile.controller" -t "ghcr.io/bookrunner/controller:${IMAGE_TAG}" "$ROOT"
docker build -f "$ROOT/Dockerfile.trigger" -t "ghcr.io/bookrunner/trigger:${IMAGE_TAG}" "$ROOT"
docker build -f "$ROOT/Dockerfile.ui" -t "ghcr.io/bookrunner/ui:${IMAGE_TAG}" "$ROOT"
docker build -f "$ROOT/Dockerfile.runbook-tools" -t "ghcr.io/bookrunner/runbook-tools:${IMAGE_TAG}" "$ROOT"
kind load docker-image "ghcr.io/bookrunner/controller:${IMAGE_TAG}" --name "$CLUSTER"
kind load docker-image "ghcr.io/bookrunner/trigger:${IMAGE_TAG}" --name "$CLUSTER"
kind load docker-image "ghcr.io/bookrunner/ui:${IMAGE_TAG}" --name "$CLUSTER"
kind load docker-image "ghcr.io/bookrunner/runbook-tools:${IMAGE_TAG}" --name "$CLUSTER"

helm upgrade --install bookrunner-crds "$ROOT/charts/bookrunner-crds" --kube-context "$CONTEXT" --wait
kubectl wait --for=condition=Established crd/runbooks.bookrunner.github.io --timeout=60s
kubectl wait --for=condition=Established crd/runbookexecutions.bookrunner.github.io --timeout=60s

helm upgrade --install bookrunner "$ROOT/charts/bookrunner" \
  --kube-context "$CONTEXT" \
  --set controller.replicas=1 \
  --set controller.tag="$IMAGE_TAG" \
  --set trigger.tag="$IMAGE_TAG" \
  --set ui.enabled=true \
  --set ui.tag="$IMAGE_TAG"

kubectl -n bookrunner-system create secret generic bookrunner-webhook-token \
  --from-literal=token=e2e-token \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: bookrunner-routes
  namespace: bookrunner-system
data:
  routes.yaml: |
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
EOF

kubectl -n bookrunner-system rollout status deploy/bookrunner-controller --timeout=120s
kubectl -n bookrunner-system rollout status deploy/bookrunner-trigger --timeout=120s
kubectl -n bookrunner-system rollout status deploy/bookrunner-ui --timeout=120s

kubectl apply -f "$ROOT/specs/sample-runbooks.yaml"
kubectl -n runbooks wait --for=condition=Ready runbook --all --timeout=120s

kubectl create -f "$ROOT/specs/sample-executions.yaml" >/tmp/bookrunner-created.txt

wait_named() {
  local needle="$1"
  local phase="$2"
  local reason="$3"
  for _ in $(seq 1 90); do
    if kubectl -n runbooks get rbx -o json | python3 -c '
import json,sys
want_phase, want_reason, needle = sys.argv[1], sys.argv[2], sys.argv[3]
items=json.load(sys.stdin)["items"]
for item in items:
    name=item["metadata"]["name"]
    if needle not in name:
        continue
    status=item.get("status",{})
    if status.get("phase")==want_phase and status.get("reason")==want_reason:
        sys.exit(0)
sys.exit(1)
' "$phase" "$reason" "$needle"; then
      return 0
    fi
    sleep 2
  done
  kubectl -n runbooks get rbx -o wide
  echo "no execution matching $needle reached $phase/$reason" >&2
  return 1
}

for _ in $(seq 1 60); do
  sa="$(kubectl -n runbooks get rbx -o json | python3 -c '
import json,sys
items=json.load(sys.stdin)["items"]
for item in items:
    if item["spec"]["runbookRef"]=="sample-list-pods" and item.get("status",{}).get("jobName"):
        print("rbx-"+item["metadata"]["uid"])
        break
')"
  if [[ -n "${sa}" ]] && kubectl -n runbooks get sa "$sa" >/dev/null 2>&1; then
    if ! kubectl auth can-i list pods -n default --as="system:serviceaccount:runbooks:${sa}" | grep -qx yes; then
      echo "sample-list-pods account cannot list pods in default" >&2
      exit 1
    fi
    if kubectl auth can-i list pods -n kube-system --as="system:serviceaccount:runbooks:${sa}" | grep -qx yes; then
      echo "sample-list-pods account can list pods in kube-system" >&2
      exit 1
    fi
    break
  fi
  sleep 1
done

wait_named sample-success Succeeded Completed
wait_named sample-failure Failed ScriptFailed
wait_named sample-nothing-to-do Skipped NothingToDo
wait_named sample-sleep Succeeded Completed
wait_named sample-list-pods Succeeded Completed
wait_named sample-success Rejected InvalidParams
wait_named sample-success Rejected OutOfScope

mode="$(kubectl -n runbooks get rbx -o json | python3 -c '
import json,sys
items=json.load(sys.stdin)["items"]
for item in items:
    if item["spec"]["runbookRef"]=="sample-success" and item.get("status",{}).get("reason")=="Completed":
        print(item.get("status",{}).get("resolved",{}).get("mode",""))
        break
')"
if [[ "$mode" != "DryRun" ]]; then
  echo "sample-success should record DryRun, got $mode" >&2
  exit 1
fi

for _ in $(seq 1 90); do
  if kubectl -n runbooks get rbx -o json | python3 -c '
import json,sys
items=json.load(sys.stdin)["items"]
sleeps=[i for i in items if i["spec"]["runbookRef"]=="sample-sleep" and i["spec"].get("params",{}).get("RB_NAME")=="sleep" and i.get("status",{}).get("phase")=="Succeeded"]
timeouts=[i for i in items if i["spec"].get("params",{}).get("RB_NAME")=="timeout" and i.get("status",{}).get("phase")=="Failed" and i.get("status",{}).get("reason")=="Timeout"]
sys.exit(0 if len(sleeps)>=2 and len(timeouts)==1 else 1)
'; then
    break
  fi
  sleep 2
done
kubectl -n runbooks get rbx -o json | python3 -c '
import json,sys
items=json.load(sys.stdin)["items"]
sleeps=[i for i in items if i["spec"]["runbookRef"]=="sample-sleep" and i["spec"].get("params",{}).get("RB_NAME")=="sleep" and i.get("status",{}).get("phase")=="Succeeded"]
timeouts=[i for i in items if i["spec"].get("params",{}).get("RB_NAME")=="timeout" and i.get("status",{}).get("phase")=="Failed" and i.get("status",{}).get("reason")=="Timeout"]
if len(sleeps)<2 or len(timeouts)!=1:
    raise SystemExit("sleep or timeout samples did not finish as expected")
'

kubectl apply -f - <<'EOF'
apiVersion: bookrunner.github.io/v1alpha1
kind: Runbook
metadata:
  name: sample-bad-image
  namespace: runbooks
spec:
  description: Uses a missing image
  owner: bookrunner
  params:
    - name: RB_NAMESPACE
      required: true
      pattern: '[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'
  target:
    namespace: $(RB_NAMESPACE)
    kind: Deployment
    name: missing
  policy:
    mode: Auto
    allowedRequesters: ["kubernetes-admin"]
    scope:
      includedNamespaces: ["*"]
    limit:
      count: 100
      window: 1h
  job:
    image: ghcr.io/bookrunner/does-not-exist:missing
    clusterRoleName: rb-sample
    timeout: 30s
    script: |
      set -euo pipefail
      echo RB_DRY_RUN
EOF
kubectl -n runbooks wait --for=condition=Ready runbook/sample-bad-image --timeout=60s
bad="$(kubectl create -f - -o jsonpath='{.metadata.name}' <<'EOF'
apiVersion: bookrunner.github.io/v1alpha1
kind: RunbookExecution
metadata:
  generateName: sample-bad-image-
  namespace: runbooks
spec:
  runbookRef: sample-bad-image
  params:
    RB_NAMESPACE: default
  trigger:
    source: manual
    requestedBy: kubernetes-admin
EOF
)"
for _ in $(seq 1 60); do
  phase="$(kubectl -n runbooks get rbx "$bad" -o jsonpath='{.status.phase}')"
  reason="$(kubectl -n runbooks get rbx "$bad" -o jsonpath='{.status.reason}')"
  if [[ "$phase" == "Failed" && "$reason" == "ImagePullFailed" ]]; then
    break
  fi
  sleep 2
done
phase="$(kubectl -n runbooks get rbx "$bad" -o jsonpath='{.status.phase}')"
reason="$(kubectl -n runbooks get rbx "$bad" -o jsonpath='{.status.reason}')"
if [[ "$phase" != "Failed" || "$reason" != "ImagePullFailed" ]]; then
  kubectl -n runbooks get rbx "$bad" -o yaml
  exit 1
fi
started="$(kubectl -n runbooks get rbx "$bad" -o jsonpath='{.status.startedAt}')"
if [[ -n "$started" ]]; then
  echo "image pull failure should leave startedAt empty" >&2
  exit 1
fi

victim="$(kubectl -n runbooks get rbx -o jsonpath='{.items[0].metadata.name}')"
jobname="$(kubectl -n runbooks get rbx "$victim" -o jsonpath='{.status.jobName}')"
kubectl -n runbooks delete rbx "$victim" --wait=true
if [[ -n "$jobname" ]]; then
  if kubectl -n runbooks get job "$jobname" >/dev/null 2>&1; then
    echo "Job $jobname still exists" >&2
    exit 1
  fi
  if kubectl -n runbooks get configmap "$jobname" >/dev/null 2>&1; then
    echo "ConfigMap $jobname still exists" >&2
    exit 1
  fi
fi

kubectl -n bookrunner-system port-forward svc/bookrunner-trigger 18080:8080 >/tmp/bookrunner-pf.log 2>&1 &
pf=$!
sleep 2
now="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
curl -fsS -X POST "http://127.0.0.1:18080/webhook/alertmanager" \
  -H "Authorization: Bearer e2e-token" \
  -H "Content-Type: application/json" \
  -d "{\"alerts\":[{\"status\":\"firing\",\"fingerprint\":\"e2e-fp\",\"startsAt\":\"$now\",\"labels\":{\"alertname\":\"BookrunnerTest\",\"namespace\":\"default\"}}]}"

alert_exec=""
for _ in $(seq 1 60); do
  alert_exec="$(kubectl -n runbooks get rbx -o json | python3 -c 'import json,sys; items=json.load(sys.stdin)["items"];
print(next((i["metadata"]["name"] for i in items if i["spec"]["runbookRef"]=="sample-success" and i["spec"]["trigger"].get("source")=="alertmanager" and i.get("status",{}).get("phase")=="Succeeded"), ""))')"
  if [[ -n "$alert_exec" ]]; then
    break
  fi
  sleep 2
done
if [[ -z "$alert_exec" ]]; then
  kill "$pf" >/dev/null 2>&1 || true
  echo "alert did not produce one Succeeded execution" >&2
  exit 1
fi

ends="$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
curl -fsS -X POST "http://127.0.0.1:18080/webhook/alertmanager" \
  -H "Authorization: Bearer e2e-token" \
  -H "Content-Type: application/json" \
  -d "{\"alerts\":[{\"status\":\"resolved\",\"fingerprint\":\"e2e-fp\",\"startsAt\":\"$now\",\"endsAt\":\"$ends\",\"labels\":{\"alertname\":\"BookrunnerTest\",\"namespace\":\"default\"}}]}"
kill "$pf" >/dev/null 2>&1 || true

for _ in $(seq 1 30); do
  resolved="$(kubectl -n runbooks get rbx "$alert_exec" -o jsonpath='{.metadata.annotations.bookrunner\.github\.io/alert-resolved-at}')"
  outcome="$(kubectl -n runbooks get rbx "$alert_exec" -o jsonpath='{.status.outcome.result}')"
  if [[ -n "$resolved" && ( "$outcome" == "Resolved" || "$outcome" == "AlreadyResolved" ) ]]; then
    break
  fi
  sleep 2
done
if [[ -z "$resolved" || ( "$outcome" != "Resolved" && "$outcome" != "AlreadyResolved" ) ]]; then
  kubectl -n runbooks get rbx "$alert_exec" -o yaml
  echo "resolved alert did not annotate the run or record an outcome" >&2
  exit 1
fi

if kubectl auth can-i get secrets -n runbooks --as=system:serviceaccount:bookrunner-system:bookrunner-ui | grep -qx yes; then
  echo "UI account can read Secrets" >&2
  exit 1
fi
if kubectl auth can-i get configmaps -n runbooks --as=system:serviceaccount:bookrunner-system:bookrunner-ui | grep -qx yes; then
  echo "UI account can read ConfigMaps" >&2
  exit 1
fi
if kubectl auth can-i get pods -n runbooks --as=system:serviceaccount:bookrunner-system:bookrunner-ui | grep -qx yes; then
  echo "UI account can read pods" >&2
  exit 1
fi
if kubectl auth can-i create runbookexecutions -n runbooks --as=system:serviceaccount:bookrunner-system:bookrunner-ui | grep -qx yes; then
  echo "UI account can create executions" >&2
  exit 1
fi

kubectl -n bookrunner-system port-forward svc/bookrunner-ui 18081:8080 >/tmp/bookrunner-ui-pf.log 2>&1 &
ui_pf=$!
sleep 2
ui_page="$(curl -fsS "http://127.0.0.1:18081/executions/${alert_exec}")"
kill "$ui_pf" >/dev/null 2>&1 || true
if ! printf "%s" "$ui_page" | grep -q "$alert_exec"; then
  echo "UI did not show the alert execution" >&2
  exit 1
fi
if ! printf "%s" "$ui_page" | grep -q "$outcome"; then
  echo "UI did not show the outcome" >&2
  exit 1
fi

kubectl -n bookrunner-system create configmap notify-recv --from-literal=server.py='
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0))
        open("/tmp/events", "a").write(self.rfile.read(n).decode() + "\n")
        self.send_response(204)
        self.end_headers()
    def log_message(self, *_):
        return
HTTPServer(("0.0.0.0", 8080), H).serve_forever()
'
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: notify-recv
  namespace: bookrunner-system
  labels:
    app: notify-recv
spec:
  containers:
    - name: notify-recv
      image: python:3.12-alpine
      command: ["python", "/server.py"]
      volumeMounts:
        - name: server
          mountPath: /server.py
          subPath: server.py
  volumes:
    - name: server
      configMap:
        name: notify-recv
EOF
kubectl -n bookrunner-system wait --for=condition=Ready pod/notify-recv --timeout=120s
kubectl -n bookrunner-system expose pod notify-recv --port=8080 --name=notify-recv
kubectl -n bookrunner-system create configmap bookrunner-notifications --from-literal=notifications.yaml='
version: v1alpha1
receivers:
  - name: e2e
    type: webhook
    url: http://notify-recv.bookrunner-system.svc:8080/hooks
    allowHTTP: true
'

for _ in $(seq 1 90); do
  events="$(kubectl -n bookrunner-system exec notify-recv -- cat /tmp/events 2>/dev/null || true)"
  if printf "%s" "$events" | grep -q '"event":"finished"' && printf "%s" "$events" | grep -q '"event":"outcome"'; then
    echo "e2e passed"
    exit 0
  fi
  sleep 2
done
kubectl -n runbooks get rbx "$alert_exec" -o yaml
echo "notification receiver did not get finished and outcome" >&2
exit 1
