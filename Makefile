CONTROLLER_GEN ?= controller-gen
SETUP_ENVTEST ?= setup-envtest
ENVTEST_K8S_VERSION ?= 1.32.0
GOLANGCI_LINT ?= golangci-lint

.PHONY: all generate manifests fmt vet test lint verify-generate envtest ci

all: generate fmt vet test

generate: manifests
	$(CONTROLLER_GEN) object paths=./api/v1alpha1
	cp config/crd/bases/*.yaml charts/bookrunner-crds/templates/

manifests:
	mkdir -p config/crd/bases
	$(CONTROLLER_GEN) crd paths=./api/v1alpha1 output:crd:artifacts:config=config/crd/bases

fmt:
	go fmt ./...

vet:
	go vet ./...

test:
	KUBEBUILDER_ASSETS="$$(cd "$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir bin/k8s -p path)" && pwd)" go test ./...

lint:
	$(GOLANGCI_LINT) run ./...

verify-generate: generate
	git diff --exit-code -- api/v1alpha1 config/crd/bases charts/bookrunner-crds/templates

envtest:
	$(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir bin/k8s

charts:
	cp config/crd/bases/*.yaml charts/bookrunner-crds/templates/

chart-lint: charts
	helm lint charts/bookrunner-crds
	helm lint charts/bookrunner
	helm template bookrunner charts/bookrunner --set namespaces.runbooks=shared --set namespaces.system=shared --set createNamespaces=false > /dev/null
	helm template bookrunner charts/bookrunner --set alertmanagerConfig.enabled=true --set 'alertmanagerConfig.alerts={KubeJobFailed}' > /dev/null
	helm template bookrunner charts/bookrunner --set ui.enabled=true > /tmp/bookrunner-ui-empty.yaml
	helm template bookrunner charts/bookrunner --set ui.enabled=true --set-json 'ui.networkPolicy.from=[{"podSelector":{"matchLabels":{"app":"oauth2-proxy"}}}]' > /tmp/bookrunner-ui-from.yaml
	helm template bookrunner charts/bookrunner --set ui.enabled=true --set namespaces.runbooks=shared --set namespaces.system=shared --set createNamespaces=false > /dev/null
	python3 test/chart/check_ui.py /tmp/bookrunner-ui-empty.yaml empty
	python3 test/chart/check_ui.py /tmp/bookrunner-ui-from.yaml filled
	helm template bookrunner charts/bookrunner | python3 test/chart/check_ui.py - disabled

e2e:
	bash test/e2e/e2e.sh

ci: verify-generate lint test chart-lint
