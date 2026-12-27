# Bookrunner MVP assumptions

This file records implementation choices made while finishing the MVP. `contracts.md` still wins if anything here disagrees with it. Decisions accepted on 25 December 2026 are marked as accepted.

## Controller

1. **Lock facts.** The controller resolves the target, reads the Lease, and passes `LockFree` and `LockHeldByThisExecution` into the rules library. A Lease whose holder execution is gone, or is final and has no Job, is treated as free and may be taken over with UID and resource-version preconditions.

2. **Access wait.** The access clock starts when the execution first enters `PreparingAccess`. Creating the ServiceAccount, RoleBinding or ConfigMap, and the SubjectAccessReview checks, are retried every second for 30 seconds. If access is still not active, the execution fails with `AccessSetupFailed`. Tests may shorten that timeout.

3. **Pending result annotation.** After a Job finishes, the controller stores the intended final phase in the annotation `bookrunner.github.io/pending-result` until access is removed and pods have stopped. The final phase is written only after that, then the Lease is released. This keeps the contract order: result first, then unlock.

4. **Deadline before exit code (accepted).** If the Job reports `DeadlineExceeded`, the controller records `Timeout`, `ImagePullFailed` or `PodNotStarted` even when the killed container also has an exit code. A normal script exit is used only when the deadline has not passed.

5. **Image pull annotation.** Seeing `ErrImagePull`, `ImagePullBackOff`, `InvalidImageName` or `ErrImageNeverPull` sets `bookrunner.github.io/image-pull-error=true` on the execution, so a later deadline can still report `ImagePullFailed` after the pod is gone.

6. **JobMissing clock.** The 60 second grace period starts at the `bookrunner.github.io/job-named-at` annotation, written just before `status.jobName`. If that annotation is missing, creation time is used.

7. **Pod stopped.** A pod is treated as stopped when its phase is `Succeeded` or `Failed`. If any Job pod is still `Pending`, `Running` or `Unknown`, the lock stays and `bookrunner_cleanup_blocked` is set.

8. **Leader election.** The process enables leader election by default, using Lease `bookrunner-controller` in `bookrunner-system`. Tests disable it.

9. **Health and metrics.** The controller serves `/healthz` and `/readyz` on 8081 and metrics on 9090. The trigger does the same, plus the webhook and explain endpoints on 8080.

10. **Retention loop.** Finished executions are deleted once a minute when `finishedAt` is older than the retention setting. The leftover sweep runs every 10 minutes.

11. **ClusterRole re-check.** Step 4 of the start sequence re-reads the ClusterRole. If it is missing or not allowed, the execution is rejected with `RunbookNotReady`. The Runbook reconciler is what sets `Ready=False`.

## Trigger

12. **requestedBy.** Alert-created executions use `system:serviceaccount:bookrunner-system:bookrunner-trigger`.

13. **Route reload.** The process stats the route file every 2 seconds. A changed invalid file keeps the last valid config and sets `bookrunner_trigger_routes_valid` to 0.

14. **TLS (accepted).** TLS is used only when both `--tls-cert` and `--tls-key` are set. The chart leaves TLS off by default for local and kind installs. Production should turn it on.

15. **Owner lookup errors.** A missing pod is not an API error. Other API errors while looking up an owner cause HTTP 503 for the whole webhook request.

## Packaging

16. **Images.** Dockerfiles build static controller and trigger binaries on distroless, and `runbook-tools` from Debian with bash, coreutils, curl, jq, CA certificates and kubectl. The tools image runs as UID 65532.

17. **Publishing.** GitHub Actions can publish images later. This workspace does not push to `ghcr.io`. Until a release workflow publishes them and the packages are made public, the "pull without logging in" check cannot pass.

18. **Chart split.** CRDs are in `charts/bookrunner-crds`. Services, RBAC, admission policies, NetworkPolicy and alert rules are in `charts/bookrunner`. Routes stay out of the chart.

19. **Controller ClusterRole (accepted).** The chart binds both an aggregated `bookrunner-controller` role and a `bookrunner-controller-base` role. Aggregation is the contract path for runbook `bind` rights. The base role is bound directly so a cluster that has not yet aggregated still lets the controller run. `envtest` does not aggregate.

20. **NetworkPolicy (noted).** Job pods deny all ingress. Egress is open unless `networkPolicy.egressCIDRs` is set. Trigger and controller allow webhook, health and metrics ports from any source inside the cluster. Tightening those sources needs the Alertmanager, kubelet and scraper identities of the target cluster.

21. **Protected namespaces in admission.** The chart splits Helm values into exact names and `startsWith` prefixes, matching the contract example.

## Tests

22. **envtest Jobs.** envtest does not run kubelets, so controller tests create Pods and set their status themselves. After a deadline test, the test marks the Pod `Failed` so cleanup can finish.

23. **End-to-end.** `test/e2e/e2e.sh` builds local `:dev` images, loads them into kind, installs the charts, and runs the samples. It is not part of `make test`.

24. **Admission tests.** The shared envtest suite installs the ValidatingAdmissionPolicies before any test runs. Manual executions in those tests set `requestedBy` to the envtest user, which `SelfSubjectReview` reports. Guarded-controller checks impersonate `system:serviceaccount:bookrunner-system:bookrunner-controller`. The in-process controller still talks as the envtest admin user, so those policies do not constrain the controller itself during envtest.

25. **Install inputs.** The Helm chart does not create the webhook token Secret or the routes ConfigMap. An install must create both before the trigger Deployment can start.

26. **Job resources.** The controller takes Job CPU and memory from flags. The chart passes the `jobResources` values through those flags.

27. **Chart CRD copies.** `make generate` copies the generated CRDs into `charts/bookrunner-crds/templates`. CI fails if those copies are stale.

28. **Routing explain.** `POST /explain/alertmanager` uses the same matcher as the webhook and creates nothing. It reports route, runbook, owner, params and whether the execution name already exists. It does not evaluate controller rules such as `Ready`, suspend, scope, lock or limit. Explain requests do not increment `bookrunner_trigger_alerts_total`. An API error while checking whether that execution already exists also returns 503.
