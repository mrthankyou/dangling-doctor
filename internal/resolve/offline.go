package resolve

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// Manifests describe part of a cluster. Some objects they reference are
// made at runtime, and the manifests show it: a Job allowed to create
// Secrets, an operator's custom resource whose pods a Service selects, a
// namespace (kube-system) whose pods the cluster runs. elsewhere returns
// why a miss is probably such a case, or "" if nothing suggests it. It is
// only used without a cluster or snapshot (inventory not authoritative).

// bootstrapRoles are the namespaced Roles the API server creates in every
// cluster (k8s.io/kubernetes plugin/pkg/auth/authorizer/rbac/bootstrappolicy).
var bootstrapRoles = map[string]map[string]bool{
	"kube-system": {
		"extension-apiserver-authentication-reader":      true,
		"system::leader-locking-kube-controller-manager": true,
		"system::leader-locking-kube-scheduler":          true,
		"system:controller:bootstrap-signer":             true,
		"system:controller:cloud-provider":               true,
		"system:controller:token-cleaner":                true,
	},
	"kube-public": {"system:controller:bootstrap-signer": true},
}

func (r *resolver) elsewhere(ref model.Reference, target schema.GroupKind, namespaces map[string]bool) string {
	if r.inv.Authoritative {
		return ""
	}
	switch target {
	case model.RoleGK:
		if bootstrapRoles[ref.Namespace][ref.Name] {
			return fmt.Sprintf("Role %q is created by the API server in every cluster", ref.Name)
		}
	case model.SecretGK:
		if who := r.creator(model.SecretGK, ref.Namespace); who != "" {
			return who + ", so it may be created at runtime"
		}
	case model.PodGK:
		if ref.Selector == nil || len(namespaces) == 0 {
			return ""
		}
		var empty []string
		for ns := range namespaces {
			if !r.hasPods(ns) {
				empty = append(empty, ns)
			}
		}
		// Only when the manifests do hold workloads, elsewhere: a Service
		// checked on its own keeps its BROKEN verdict.
		if len(empty) == len(namespaces) && r.inv.Pods().Len() > 0 {
			sort.Strings(empty)
			return fmt.Sprintf("the manifests hold no pods or workloads in namespace %s; its pods come from elsewhere", strings.Join(empty, ", "))
		}
		if o := r.operatorFor(ref.Selector, namespaces); o != nil {
			return fmt.Sprintf("the selector names %s; its operator probably creates the pods", o.ID())
		}
		for _, ns := range sortedKeys(namespaces) {
			if who := r.creator(model.PodGK, ns); who != "" {
				return who + ", so the pods may be created at runtime"
			}
		}
	}
	return ""
}

func (r *resolver) hasPods(ns string) bool {
	for _, t := range r.inv.Pods().Targets() {
		if t.Namespace == ns {
			return true
		}
	}
	return false
}

// operatorFor returns a custom resource in the namespaces whose name is a
// value the selector requires under a key that names the resource's kind
// or API group (operators label their pods with the name of the resource
// they were made for: operator.prometheus.io/name, alertmanager,
// strimzi.io/cluster, ...). A resource that merely shares a name with an
// app (a Certificate "web" next to app: web) does not count.
func (r *resolver) operatorFor(m model.Matcher, namespaces map[string]bool) *model.Object {
	pairs := m.RequiredPairs()
	if len(pairs) == 0 {
		return nil
	}
	for _, o := range r.inv.All() {
		if _, known := model.Namespaced(o.GK()); known || !namespaces[o.Namespace] {
			continue
		}
		for _, p := range pairs {
			if p[1] == o.Name && keyNames(p[0], o.GK()) {
				return o
			}
		}
	}
	return nil
}

// keyNames reports whether a label key refers to kind k: the key contains
// the kind (ignoring case and punctuation: thanos-ruler, ThanosRuler), or
// its prefix is the API group or a parent domain of it (strimzi.io for
// kafka.strimzi.io).
func keyNames(key string, k schema.GroupKind) bool {
	if strings.Contains(alnum(key), alnum(k.Kind)) {
		return true
	}
	// Generic instance keys (RabbitmqCluster: app.kubernetes.io/name;
	// Zalando postgresql: cluster-name), unless the resource is one that
	// sits next to an app under the app's name and makes no pods.
	if instanceKeys[key] || strings.HasSuffix(key, "cluster-name") {
		return !companionGroups[k.Group] && !companionKinds[k.Kind]
	}
	prefix, _, found := strings.Cut(key, "/")
	return found && prefix != "" && (k.Group == prefix || strings.HasSuffix(k.Group, "."+prefix))
}

var instanceKeys = map[string]bool{"app.kubernetes.io/name": true, "app.kubernetes.io/instance": true}

// companionGroups and companionKinds make no pods: monitoring, certificates,
// secrets, routing and autoscaling resources named after the app.
var companionGroups = map[string]bool{
	"cert-manager.io": true, "external-secrets.io": true, "bitnami.com": true, "keda.sh": true,
	"autoscaling.k8s.io": true, "gateway.networking.k8s.io": true, "networking.istio.io": true,
	"security.istio.io": true, "traefik.io": true, "traefik.containo.us": true, "configuration.konghq.com": true,
	"cilium.io": true, "crd.projectcalico.org": true, "projectcalico.org": true, "policy.linkerd.io": true,
}
var companionKinds = map[string]bool{
	"ServiceMonitor": true, "PodMonitor": true, "PrometheusRule": true, "Probe": true,
	"ScrapeConfig": true, "AlertmanagerConfig": true,
}

func alnum(s string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			return c
		case c >= 'A' && c <= 'Z':
			return c + 'a' - 'A'
		}
		return -1
	}, s)
}

// creatable lists, per kind of target, the resources whose create
// permission means such targets may appear at runtime: Secrets themselves;
// for pods also the workloads that make them.
var creatable = map[schema.GroupKind][]schema.GroupResource{
	model.SecretGK: {{Group: "", Resource: "secrets"}},
	model.PodGK: {
		{Group: "", Resource: "pods"},
		{Group: "apps", Resource: "deployments"}, {Group: "apps", Resource: "statefulsets"},
		{Group: "apps", Resource: "daemonsets"}, {Group: "apps", Resource: "replicasets"},
		{Group: "batch", Resource: "jobs"}, {Group: "batch", Resource: "cronjobs"},
	},
}

// creator returns a ServiceAccount that the Roles and ClusterRoles in the
// manifests allow to create target objects in namespace ns, as text, or "".
func (r *resolver) creator(target schema.GroupKind, ns string) string {
	if r.creators == nil {
		r.creators = map[schema.GroupKind]map[string]string{}
	}
	byNS, done := r.creators[target]
	if !done {
		byNS = r.findCreators(creatable[target])
		r.creators[target] = byNS
	}
	if who := byNS[ns]; who != "" {
		return fmt.Sprintf("%s in namespace %s", who, ns)
	}
	if who := byNS["*"]; who != "" {
		return fmt.Sprintf("%s in every namespace", who)
	}
	return ""
}

// findCreators maps a namespace ("*" for all) to the first binding whose
// ServiceAccount may create one of the resources there.
func (r *resolver) findCreators(resources []schema.GroupResource) map[string]string {
	out := map[string]string{}
	canCreate := func(role *model.Object) string {
		if role == nil {
			return ""
		}
		rules, _, _ := unstructured.NestedSlice(role.Raw, "rules")
		for _, x := range rules {
			rule, _ := x.(map[string]interface{})
			// resourceNames cannot authorize create. A wildcard resource is
			// an admin-like role (Argo CD's controller, a GitOps agent):
			// it says nothing about what this namespace creates, and
			// trusting it would hide every typo.
			if !hasAny(rule["verbs"], "create", "*") || hasItems(rule["resourceNames"]) {
				continue
			}
			for _, gr := range resources {
				if hasAny(rule["apiGroups"], gr.Group, "*") && hasAny(rule["resources"], gr.Resource) {
					return gr.Resource
				}
			}
		}
		return ""
	}
	for _, b := range append(r.inv.List(model.RoleBindingGK), r.inv.List(model.ClusterRoleBindingGK)...) {
		kind, _, _ := unstructured.NestedString(b.Raw, "roleRef", "kind")
		name, _, _ := unstructured.NestedString(b.Raw, "roleRef", "name")
		var role *model.Object
		switch kind {
		case "Role":
			role = r.inv.Get(model.RoleGK, b.Namespace, name)
		case "ClusterRole":
			role = r.inv.Get(model.ClusterRoleGK, "", name)
		}
		res := canCreate(role)
		if res == "" {
			continue
		}
		ns := b.Namespace // a RoleBinding grants in its own namespace
		if b.GK() == model.ClusterRoleBindingGK {
			ns = "*"
		}
		subjects, _, _ := unstructured.NestedSlice(b.Raw, "subjects")
		for _, x := range subjects {
			s, _ := x.(map[string]interface{})
			if s["kind"] != "ServiceAccount" || out[ns] != "" {
				continue
			}
			sns, _ := s["namespace"].(string)
			if sns == "" {
				sns = b.Namespace
			}
			sname, _ := s["name"].(string)
			out[ns] = fmt.Sprintf("the manifests let ServiceAccount %s/%s create %s (%s)", sns, sname, res, b.ID())
		}
	}
	return out
}

func hasItems(v interface{}) bool {
	l, _ := v.([]interface{})
	return len(l) > 0
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func hasAny(list interface{}, want ...string) bool {
	l, _ := list.([]interface{})
	for _, v := range l {
		for _, w := range want {
			if v == w {
				return true
			}
		}
	}
	return false
}
