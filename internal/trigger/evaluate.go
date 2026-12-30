package trigger

import (
	"context"
	"fmt"

	"github.com/bookrunner/bookrunner/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
)

const (
	explainMatched = "matched"
)

// AlertExplanation is the routing result for one alert. It does not create an execution.
type AlertExplanation struct {
	Fingerprint     string            `json:"fingerprint,omitempty"`
	Result          string            `json:"result"`
	Message         string            `json:"message,omitempty"`
	Route           string            `json:"route,omitempty"`
	Runbook         string            `json:"runbook,omitempty"`
	ExecutionName   string            `json:"executionName,omitempty"`
	ExecutionExists bool              `json:"executionExists,omitempty"`
	WouldCreate     bool              `json:"wouldCreate"`
	Owner           *Owner            `json:"owner,omitempty"`
	Params          map[string]string `json:"params,omitempty"`
	MissingParam    string            `json:"missingParam,omitempty"`
	MissingField    string            `json:"missingField,omitempty"`
}

func (s *Server) evaluateAlert(ctx context.Context, item alert) (AlertExplanation, error) {
	out := AlertExplanation{Fingerprint: item.Fingerprint}
	if item.Labels["bookrunner_internal"] == "true" {
		out.Result = resultInternal
		out.Message = "alerts from Bookrunner itself are ignored"
		return out, nil
	}
	if item.Status == "resolved" {
		if item.Fingerprint == "" || item.EndsAt.IsZero() || !validLabelValue(item.Fingerprint) {
			out.Result = resultMissingValue
			out.Message = "resolved alert missing fingerprint or endsAt"
			return out, nil
		}
		out.Result = resultResolved
		out.Message = "resolved alerts update matching executions"
		return out, nil
	}
	if item.Fingerprint == "" || item.StartsAt.IsZero() {
		out.Result = resultMissingValue
		out.Message = "alert missing fingerprint or startsAt"
		return out, nil
	}
	cfg := s.current()
	if cfg == nil {
		return out, fmt.Errorf("routes not loaded")
	}
	if s.now().Sub(item.StartsAt) > cfg.MaxAlertAge {
		out.Result = resultTooOld
		out.Message = "alert is older than maxAlertAge"
		return out, nil
	}

	values := map[string]string{}
	for k, v := range item.Labels {
		values[k] = v
	}

	var chosen *Route
	for i := range cfg.Routes {
		route := cfg.Routes[i]
		if route.Source != "alertmanager" {
			continue
		}
		if s.NeedsOwnerLookup(cfg, route, values) {
			owner, err := LookupOwner(ctx, s.reader(), item.Labels["namespace"], item.Labels["pod"])
			if err != nil {
				out.Route = route.Name
				return out, err
			}
			if owner != nil {
				values["owner.kind"] = owner.Kind
				values["owner.name"] = owner.Name
				out.Owner = owner
			}
		}
		if matchRoute(route, values) {
			chosen = &cfg.Routes[i]
			break
		}
	}
	if chosen == nil {
		out.Result = resultNoRoute
		out.Message = "no matching route"
		return out, nil
	}

	out.Route = chosen.Name
	out.Runbook = chosen.Runbook
	out.ExecutionName = ExecutionName(chosen.Runbook, item.Fingerprint, item.StartsAt)
	params := map[string]string{}
	for name, param := range chosen.Params {
		value := param.Value
		if param.From != "" {
			value = values[param.From]
		}
		if value == "" {
			out.Result = resultMissingValue
			out.MissingParam = name
			out.MissingField = param.From
			out.Params = params
			out.Message = fmt.Sprintf("route %s missing value for %s", chosen.Name, name)
			return out, nil
		}
		params[name] = value
	}
	out.Params = params
	out.Result = explainMatched
	out.WouldCreate = true
	out.Message = "the webhook would create this execution"
	if s.Client != nil {
		var existing v1alpha1.RunbookExecution
		err := s.Client.Get(ctx, types.NamespacedName{Namespace: s.namespace(), Name: out.ExecutionName}, &existing)
		if err == nil {
			out.ExecutionExists = true
			out.WouldCreate = false
			out.Message = "an execution with this name already exists"
		} else if !apierrors.IsNotFound(err) {
			return out, err
		}
	}
	return out, nil
}
