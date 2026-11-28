// Package extract finds the selector and name references in built-in
// Kubernetes kinds.
package extract

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/mrthankyou/kubectl-dangling/internal/inventory"
	"github.com/mrthankyou/kubectl-dangling/internal/model"
	"github.com/mrthankyou/kubectl-dangling/internal/selector"
)

// Check ids of the built-in checks.
const (
	CheckServiceSelector      = "service-selector"
	CheckWorkloadSelector     = "workload-selector"
	CheckNetpolPodSelector    = "netpol-pod-selector"
	CheckNetpolNSSelector     = "netpol-namespace-selector"
	CheckPDBSelector          = "pdb-selector"
	CheckNodeSelector         = "node-selector"
	CheckNodeAffinity         = "node-affinity"
	CheckPodAffinity          = "pod-affinity"
	CheckPodAntiAffinity      = "pod-anti-affinity"
	CheckTopologySpread       = "topology-spread"
	CheckServiceAccountRef    = "serviceaccount-ref"
	CheckSecretRef            = "secret-ref"
	CheckConfigMapRef         = "configmap-ref"
	CheckPVCRef               = "pvc-ref"
	CheckStorageClassRef      = "storageclass-ref"
	CheckPriorityClassRef     = "priorityclass-ref"
	CheckRuntimeClassRef      = "runtimeclass-ref"
	CheckIngressClassRef      = "ingressclass-ref"
	CheckIngressBackend       = "ingress-backend"
	CheckRoleRef              = "rolebinding-roleref"
	CheckSelectorParseError   = "selector-parse-error"
	CheckUpgradeLabelRemoved  = "upgrade-label-removed"
	CheckUpgradeLabelDeprec   = "upgrade-label-deprecated"
	requiredNodeAffinityField = "affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution"
)

// BuiltinChecks lists every built-in check id with a one-line description.
var BuiltinChecks = [][2]string{
	{CheckServiceSelector, "Service selector matches no pod"},
	{CheckWorkloadSelector, "Workload selector does not match its own pod template"},
	{CheckNetpolPodSelector, "NetworkPolicy pod selector matches no pod"},
	{CheckNetpolNSSelector, "NetworkPolicy namespace selector matches no namespace"},
	{CheckPDBSelector, "PodDisruptionBudget selector matches no pod"},
	{CheckNodeSelector, "nodeSelector matches no node"},
	{CheckNodeAffinity, "Node affinity matches no node"},
	{CheckPodAffinity, "Pod affinity selector matches no pod"},
	{CheckPodAntiAffinity, "Pod anti-affinity selector matches no pod"},
	{CheckTopologySpread, "Topology spread selector matches no pod"},
	{CheckServiceAccountRef, "Referenced ServiceAccount does not exist"},
	{CheckSecretRef, "Referenced Secret does not exist"},
	{CheckConfigMapRef, "Referenced ConfigMap does not exist"},
	{CheckPVCRef, "Referenced PersistentVolumeClaim does not exist"},
	{CheckStorageClassRef, "Referenced StorageClass does not exist"},
	{CheckPriorityClassRef, "Referenced PriorityClass does not exist"},
	{CheckRuntimeClassRef, "Referenced RuntimeClass does not exist"},
	{CheckIngressClassRef, "Referenced IngressClass does not exist"},
	{CheckIngressBackend, "Ingress backend Service or port does not exist"},
	{CheckRoleRef, "Role or ClusterRole named in roleRef does not exist"},
	{CheckSelectorParseError, "Selector could not be parsed"},
	{CheckUpgradeLabelRemoved, "Selector depends on a label the target Kubernetes version removes"},
	{CheckUpgradeLabelDeprec, "Selector depends on a deprecated label"},
}

type extractor struct {
	inv  *inventory.Inventory
	refs []model.Reference
}

// Builtin returns every reference found in built-in kinds.
func Builtin(inv *inventory.Inventory) []model.Reference {
	e := &extractor{inv: inv}
	for _, o := range inv.All() {
		k := o.GK()
		if model.PodTemplatePath(k) != nil {
			e.workload(o, k)
			continue
		}
		switch k {
		case model.ServiceGK:
			e.service(o)
		case model.NetworkPolicyGK:
			e.networkPolicy(o)
		case model.PDBGK:
			e.pdb(o)
		case model.PVCGK:
			e.pvc(o)
		case model.IngressGK, legacyIngressGK:
			e.ingress(o)
		case model.RoleBindingGK, model.ClusterRoleBindingGK:
			e.roleBinding(o)
		case model.ServiceAccountGK:
			e.serviceAccount(o)
		}
	}
	return e.refs
}

func convert(in map[string]interface{}, out interface{}) error {
	return runtime.DefaultUnstructuredConverter.FromUnstructured(in, out)
}

func (e *extractor) warn(o *model.Object, err error) {
	e.inv.Warnings = append(e.inv.Warnings, fmt.Sprintf("%s: cannot decode: %v", o.ID(), err))
}

func (e *extractor) add(r model.Reference) { e.refs = append(e.refs, r) }

// sel emits a selector reference, unless the selector matches everything.
func (e *extractor) sel(r model.Reference, m model.Matcher, err error) {
	if err != nil {
		r.FixedCheck = CheckSelectorParseError
		r.FixedSeverity = model.Broken
		r.FixedReason = "invalid selector: " + err.Error()
		e.add(r)
		return
	}
	if m == nil || (m.Empty() && r.NamespaceSelector == nil) {
		return
	}
	r.Selector = m
	e.add(r)
}

// name emits a name reference, unless the name is empty.
func (e *extractor) name(o *model.Object, check, path string, target schema.GroupKind, ns, name string) {
	if name == "" {
		return
	}
	e.add(model.Reference{Check: check, Owner: o, FieldPath: path, Target: target, Namespace: ns, Name: name})
}

// pullSecret emits an imagePullSecrets reference. The kubelet only logs a
// warning for a missing one and pulls without it, so a miss is RISKY: it
// breaks only images that need the credentials.
func (e *extractor) pullSecret(o *model.Object, path, ns, name string) {
	if name == "" {
		return
	}
	e.add(model.Reference{Check: CheckSecretRef, Owner: o, FieldPath: path, Target: model.SecretGK, Namespace: ns, Name: name, MissSeverity: model.Risky})
}

// ---- workloads and pods ----

func (e *extractor) workload(o *model.Object, k schema.GroupKind) {
	// Objects managed by a controller we also hold are checked through that
	// controller's template, so one problem is one finding.
	if e.inv.WorkloadController(o) != nil {
		return
	}
	if (k == model.PodGK && inventory.Finished(o)) || inventory.Idle(o) {
		return // runs no pods: a finished Pod or Job, an old ReplicaSet
	}
	path := model.PodTemplatePath(k)
	tmplRaw := o.Raw
	if len(path) > 0 {
		m, found, _ := unstructured.NestedMap(o.Raw, path...)
		if !found {
			return
		}
		tmplRaw = m
	}
	var tmpl corev1.PodTemplateSpec
	if err := convert(tmplRaw, &tmpl); err != nil {
		e.warn(o, err)
		return
	}
	base := strings.Join(append(append([]string{}, path...), "spec"), ".")

	if k != model.PodGK && k != model.CronJobGK {
		if raw, found, _ := unstructured.NestedMap(o.Raw, "spec", "selector"); found {
			if k == model.RCGK { // a plain label map
				raw = map[string]interface{}{"matchLabels": raw}
			}
			var ls metav1.LabelSelector
			r := model.Reference{Check: CheckWorkloadSelector, Owner: o, FieldPath: "spec.selector", Target: model.PodGK}
			if err := convert(raw, &ls); err != nil {
				e.sel(r, nil, err)
			} else if m, err := selector.FromLabelSelector(&ls); err != nil {
				e.sel(r, nil, err)
			} else if !m.Empty() && !m.Matches(tmpl.Labels) {
				r.Selector = m
				r.FixedSeverity = model.Broken
				r.FixedReason = "selector does not match the labels of its own pod template"
				e.add(r)
			}
		}
	}
	if k == model.StatefulSetGK {
		vcts, _, _ := unstructured.NestedSlice(o.Raw, "spec", "volumeClaimTemplates")
		for i, v := range vcts {
			if m, ok := v.(map[string]interface{}); ok {
				sc, _, _ := unstructured.NestedString(m, "spec", "storageClassName")
				e.name(o, CheckStorageClassRef, fmt.Sprintf("spec.volumeClaimTemplates[%d].spec.storageClassName", i), model.StorageClassGK, "", sc)
			}
		}
	}
	e.podSpec(o, base, &tmpl.Spec)
}

func (e *extractor) podSpec(o *model.Object, base string, spec *corev1.PodSpec) {
	ns := o.Namespace
	e.nodeScheduling(o, base, spec)

	if a := spec.Affinity; a != nil {
		if a.PodAffinity != nil {
			e.podAffinityTerms(o, CheckPodAffinity, base+".affinity.podAffinity",
				a.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution, a.PodAffinity.PreferredDuringSchedulingIgnoredDuringExecution)
		}
		if a.PodAntiAffinity != nil {
			e.podAffinityTerms(o, CheckPodAntiAffinity, base+".affinity.podAntiAffinity",
				a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution, a.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution)
		}
	}
	for i, c := range spec.TopologySpreadConstraints {
		if c.LabelSelector == nil {
			continue
		}
		m, err := selector.FromLabelSelector(c.LabelSelector)
		e.sel(model.Reference{Check: CheckTopologySpread, Owner: o, Target: model.PodGK,
			FieldPath: fmt.Sprintf("%s.topologySpreadConstraints[%d].labelSelector", base, i)}, m, err)
	}

	sa := spec.ServiceAccountName
	saPath := base + ".serviceAccountName"
	if sa == "" && spec.DeprecatedServiceAccount != "" {
		sa, saPath = spec.DeprecatedServiceAccount, base+".serviceAccount"
	}
	e.name(o, CheckServiceAccountRef, saPath, model.ServiceAccountGK, ns, sa)
	for i, s := range spec.ImagePullSecrets {
		e.pullSecret(o, fmt.Sprintf("%s.imagePullSecrets[%d].name", base, i), ns, s.Name)
	}
	e.name(o, CheckPriorityClassRef, base+".priorityClassName", model.PriorityClassGK, "", spec.PriorityClassName)
	if spec.RuntimeClassName != nil {
		e.name(o, CheckRuntimeClassRef, base+".runtimeClassName", model.RuntimeClassGK, "", *spec.RuntimeClassName)
	}

	for i, v := range spec.Volumes {
		p := fmt.Sprintf("%s.volumes[%d]", base, i)
		switch {
		case v.Secret != nil && !isTrue(v.Secret.Optional):
			e.name(o, CheckSecretRef, p+".secret.secretName", model.SecretGK, ns, v.Secret.SecretName)
		case v.ConfigMap != nil && !isTrue(v.ConfigMap.Optional):
			e.name(o, CheckConfigMapRef, p+".configMap.name", model.ConfigMapGK, ns, v.ConfigMap.Name)
		case v.PersistentVolumeClaim != nil:
			e.name(o, CheckPVCRef, p+".persistentVolumeClaim.claimName", model.PVCGK, ns, v.PersistentVolumeClaim.ClaimName)
		case v.Ephemeral != nil && v.Ephemeral.VolumeClaimTemplate != nil:
			if sc := v.Ephemeral.VolumeClaimTemplate.Spec.StorageClassName; sc != nil {
				e.name(o, CheckStorageClassRef, p+".ephemeral.volumeClaimTemplate.spec.storageClassName", model.StorageClassGK, "", *sc)
			}
		case v.CSI != nil && v.CSI.NodePublishSecretRef != nil:
			e.name(o, CheckSecretRef, p+".csi.nodePublishSecretRef.name", model.SecretGK, ns, v.CSI.NodePublishSecretRef.Name)
		case v.CephFS != nil && v.CephFS.SecretRef != nil:
			e.name(o, CheckSecretRef, p+".cephfs.secretRef.name", model.SecretGK, ns, v.CephFS.SecretRef.Name)
		case v.RBD != nil && v.RBD.SecretRef != nil:
			e.name(o, CheckSecretRef, p+".rbd.secretRef.name", model.SecretGK, ns, v.RBD.SecretRef.Name)
		case v.ISCSI != nil && v.ISCSI.SecretRef != nil:
			e.name(o, CheckSecretRef, p+".iscsi.secretRef.name", model.SecretGK, ns, v.ISCSI.SecretRef.Name)
		case v.FlexVolume != nil && v.FlexVolume.SecretRef != nil:
			e.name(o, CheckSecretRef, p+".flexVolume.secretRef.name", model.SecretGK, ns, v.FlexVolume.SecretRef.Name)
		case v.AzureFile != nil:
			e.name(o, CheckSecretRef, p+".azureFile.secretName", model.SecretGK, ns, v.AzureFile.SecretName)
		case v.Projected != nil:
			for j, src := range v.Projected.Sources {
				sp := fmt.Sprintf("%s.projected.sources[%d]", p, j)
				if src.Secret != nil && !isTrue(src.Secret.Optional) {
					e.name(o, CheckSecretRef, sp+".secret.name", model.SecretGK, ns, src.Secret.Name)
				}
				if src.ConfigMap != nil && !isTrue(src.ConfigMap.Optional) {
					e.name(o, CheckConfigMapRef, sp+".configMap.name", model.ConfigMapGK, ns, src.ConfigMap.Name)
				}
			}
		}
	}

	containers := func(field string, list []corev1.Container) {
		for i, c := range list {
			e.container(o, fmt.Sprintf("%s.%s[%d]", base, field, i), c.Env, c.EnvFrom)
		}
	}
	containers("initContainers", spec.InitContainers)
	containers("containers", spec.Containers)
	for i, c := range spec.EphemeralContainers {
		e.container(o, fmt.Sprintf("%s.ephemeralContainers[%d]", base, i), c.Env, c.EnvFrom)
	}
}

func (e *extractor) container(o *model.Object, p string, env []corev1.EnvVar, envFrom []corev1.EnvFromSource) {
	ns := o.Namespace
	for i, ev := range env {
		if ev.ValueFrom == nil {
			continue
		}
		ep := fmt.Sprintf("%s.env[%d].valueFrom", p, i)
		if r := ev.ValueFrom.SecretKeyRef; r != nil && !isTrue(r.Optional) {
			e.name(o, CheckSecretRef, ep+".secretKeyRef.name", model.SecretGK, ns, r.Name)
		}
		if r := ev.ValueFrom.ConfigMapKeyRef; r != nil && !isTrue(r.Optional) {
			e.name(o, CheckConfigMapRef, ep+".configMapKeyRef.name", model.ConfigMapGK, ns, r.Name)
		}
	}
	for i, ef := range envFrom {
		ep := fmt.Sprintf("%s.envFrom[%d]", p, i)
		if r := ef.SecretRef; r != nil && !isTrue(r.Optional) {
			e.name(o, CheckSecretRef, ep+".secretRef.name", model.SecretGK, ns, r.Name)
		}
		if r := ef.ConfigMapRef; r != nil && !isTrue(r.Optional) {
			e.name(o, CheckConfigMapRef, ep+".configMapRef.name", model.ConfigMapGK, ns, r.Name)
		}
	}
}

func isTrue(b *bool) bool { return b != nil && *b }

func contains(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// nodeScheduling checks nodeSelector and required nodeAffinity together: a
// pod needs one node that satisfies the nodeSelector AND at least one term.
func (e *extractor) nodeScheduling(o *model.Object, base string, spec *corev1.PodSpec) {
	var nodeSel model.Matcher
	if len(spec.NodeSelector) > 0 {
		nodeSel = selector.FromMap(spec.NodeSelector)
	}
	var required *corev1.NodeSelector
	var preferred []corev1.PreferredSchedulingTerm
	if spec.Affinity != nil && spec.Affinity.NodeAffinity != nil {
		required = spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution
		preferred = spec.Affinity.NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution
	}

	parentPath := ""
	reqPath := base + "." + requiredNodeAffinityField
	var terms []model.Matcher
	var empty []int
	if required != nil {
		for i, t := range required.NodeSelectorTerms {
			m, err := selector.FromNodeSelectorTerm(t)
			if err != nil {
				// Report the bad term; nodeSelector and the preferred terms
				// are still checked below, without the required affinity.
				e.sel(model.Reference{Check: CheckNodeAffinity, Owner: o, Target: model.NodeGK,
					FieldPath: fmt.Sprintf("%s.nodeSelectorTerms[%d]", reqPath, i)}, nil, err)
				terms = nil
				break
			}
			if m.Empty() {
				// "A null or empty node selector term matches no objects."
				empty = append(empty, i)
				terms = append(terms, selector.None())
				continue
			}
			terms = append(terms, m)
		}
	}
	if len(terms) > 0 {
		parentPath = reqPath
		if len(empty) == len(terms) {
			e.add(model.Reference{Check: CheckNodeAffinity, Owner: o, Target: model.NodeGK, FieldPath: reqPath,
				FixedSeverity: model.Broken, FixedReason: "every nodeSelectorTerm is empty, and an empty term matches no nodes: the pod cannot be scheduled"})
			return
		}
		e.sel(model.Reference{Check: CheckNodeAffinity, Owner: o, Target: model.NodeGK, FieldPath: reqPath},
			selector.And(nodeSel, selector.Or(terms...)), nil)
		for _, i := range empty {
			e.add(model.Reference{Check: CheckNodeAffinity, Owner: o, Target: model.NodeGK, Soft: true, ParentPath: reqPath,
				FieldPath:     fmt.Sprintf("%s.nodeSelectorTerms[%d]", reqPath, i),
				FixedSeverity: model.Risky, FixedReason: "this nodeSelectorTerm is empty, and an empty term matches no nodes (the other terms still apply)"})
		}
		if len(terms) > 1 {
			for i, t := range terms {
				if contains(empty, i) {
					continue
				}
				e.sel(model.Reference{Check: CheckNodeAffinity, Owner: o, Target: model.NodeGK, Soft: true, ParentPath: reqPath,
					FieldPath: fmt.Sprintf("%s.nodeSelectorTerms[%d]", reqPath, i)}, selector.And(nodeSel, t), nil)
			}
		}
	} else if nodeSel != nil {
		parentPath = base + ".nodeSelector"
		e.sel(model.Reference{Check: CheckNodeSelector, Owner: o, Target: model.NodeGK, FieldPath: parentPath}, nodeSel, nil)
	}

	for i, p := range preferred {
		m, err := selector.FromNodeSelectorTerm(p.Preference)
		e.sel(model.Reference{Check: CheckNodeAffinity, Owner: o, Target: model.NodeGK, Soft: true, ParentPath: parentPath,
			FieldPath: fmt.Sprintf("%s.affinity.nodeAffinity.preferredDuringSchedulingIgnoredDuringExecution[%d].preference", base, i)}, m, err)
	}
}

func (e *extractor) podAffinityTerms(o *model.Object, check, base string, required []corev1.PodAffinityTerm, preferred []corev1.WeightedPodAffinityTerm) {
	emit := func(path string, t corev1.PodAffinityTerm, soft bool) {
		if t.LabelSelector == nil {
			// "If it's null, this PodAffinityTerm matches with no Pods." For a
			// required affinity term that means the pod can never be placed;
			// for anti-affinity or a preferred term it is merely a no-op.
			if check == CheckPodAffinity && !soft {
				e.add(model.Reference{Check: check, Owner: o, Target: model.PodGK, FieldPath: path + ".labelSelector",
					FixedSeverity: model.Broken, FixedReason: "labelSelector is not set, so this required term matches no pods: the pod cannot be scheduled"})
			}
			return
		}
		r := model.Reference{Check: check, Owner: o, Target: model.PodGK, FieldPath: path + ".labelSelector", Soft: soft,
			Namespaces: t.Namespaces}
		if t.NamespaceSelector != nil {
			nm, err := selector.FromLabelSelector(t.NamespaceSelector)
			if err != nil {
				r.FieldPath = path + ".namespaceSelector"
				e.sel(r, nil, err)
				return
			}
			if nm.Empty() {
				r.AllNamespaces = true
			} else {
				r.NamespaceSelector = nm
			}
		}
		m, err := selector.FromLabelSelector(t.LabelSelector)
		e.sel(r, m, err)
	}
	for i, t := range required {
		emit(fmt.Sprintf("%s.requiredDuringSchedulingIgnoredDuringExecution[%d]", base, i), t, false)
	}
	for i, t := range preferred {
		emit(fmt.Sprintf("%s.preferredDuringSchedulingIgnoredDuringExecution[%d].podAffinityTerm", base, i), t.PodAffinityTerm, true)
	}
}

// ---- other kinds ----

func (e *extractor) service(o *model.Object) {
	if t, _, _ := unstructured.NestedString(o.Raw, "spec", "type"); t == "ExternalName" {
		return
	}
	labels, _, err := unstructured.NestedStringMap(o.Raw, "spec", "selector")
	if err != nil {
		e.warn(o, err)
		return
	}
	e.sel(model.Reference{Check: CheckServiceSelector, Owner: o, FieldPath: "spec.selector", Target: model.PodGK},
		selector.FromMap(labels), nil)
}

func (e *extractor) pdb(o *model.Object) {
	r := model.Reference{Check: CheckPDBSelector, Owner: o, FieldPath: "spec.selector", Target: model.PodGK}
	raw, found, _ := unstructured.NestedMap(o.Raw, "spec", "selector")
	if !found { // absent or null
		r.FixedSeverity = model.Broken
		r.FixedReason = "the PodDisruptionBudget has no selector, and a null selector matches no pods: it protects nothing"
		e.add(r)
		return
	}
	var ls metav1.LabelSelector
	if err := convert(raw, &ls); err != nil {
		e.sel(r, nil, err)
		return
	}
	m, err := selector.FromLabelSelector(&ls)
	if err == nil && m.Empty() && o.APIVersion == "policy/v1beta1" {
		// policy/v1 made an empty selector match every pod in the
		// namespace; in v1beta1 it matches none.
		r.FixedSeverity = model.Broken
		r.FixedReason = "in policy/v1beta1 an empty selector matches no pods: the PodDisruptionBudget protects nothing (in policy/v1 it would match every pod)"
		e.add(r)
		return
	}
	e.sel(r, m, err)
}

func (e *extractor) networkPolicy(o *model.Object) {
	var np networkingv1.NetworkPolicy
	if err := convert(o.Raw, &np); err != nil {
		e.warn(o, err)
		return
	}
	m, err := selector.FromLabelSelector(&np.Spec.PodSelector)
	e.sel(model.Reference{Check: CheckNetpolPodSelector, Owner: o, FieldPath: "spec.podSelector", Target: model.PodGK}, m, err)

	peer := func(path string, p networkingv1.NetworkPolicyPeer) {
		var podSel, nsSel *selector.Requirements
		var err error
		if p.PodSelector != nil {
			if podSel, err = selector.FromLabelSelector(p.PodSelector); err != nil {
				e.sel(model.Reference{Check: CheckNetpolPodSelector, Owner: o, FieldPath: path + ".podSelector", Target: model.PodGK}, nil, err)
				return
			}
		}
		if p.NamespaceSelector != nil {
			if nsSel, err = selector.FromLabelSelector(p.NamespaceSelector); err != nil {
				e.sel(model.Reference{Check: CheckNetpolNSSelector, Owner: o, FieldPath: path + ".namespaceSelector", Target: model.NamespaceGK}, nil, err)
				return
			}
		}
		switch {
		case nsSel == nil && podSel != nil:
			e.sel(model.Reference{Check: CheckNetpolPodSelector, Owner: o, FieldPath: path + ".podSelector", Target: model.PodGK}, podSel, nil)
		case nsSel != nil && (podSel == nil || podSel.Empty()):
			e.sel(model.Reference{Check: CheckNetpolNSSelector, Owner: o, FieldPath: path + ".namespaceSelector", Target: model.NamespaceGK}, nsSel, nil)
		case nsSel != nil && nsSel.Empty():
			e.sel(model.Reference{Check: CheckNetpolPodSelector, Owner: o, FieldPath: path + ".podSelector", Target: model.PodGK, AllNamespaces: true}, podSel, nil)
		case nsSel != nil:
			// Pods matching podSelector inside namespaces matching namespaceSelector.
			e.sel(model.Reference{Check: CheckNetpolPodSelector, Owner: o, FieldPath: path, Target: model.PodGK, NamespaceSelector: nsSel}, podSel, nil)
		}
	}
	for i, rule := range np.Spec.Ingress {
		for j, p := range rule.From {
			peer(fmt.Sprintf("spec.ingress[%d].from[%d]", i, j), p)
		}
	}
	for i, rule := range np.Spec.Egress {
		for j, p := range rule.To {
			peer(fmt.Sprintf("spec.egress[%d].to[%d]", i, j), p)
		}
	}
}

func (e *extractor) pvc(o *model.Object) {
	// A bound claim keeps working even if its class has since been deleted.
	if phase, _, _ := unstructured.NestedString(o.Raw, "status", "phase"); phase == "Bound" {
		return
	}
	sc, _, _ := unstructured.NestedString(o.Raw, "spec", "storageClassName")
	e.name(o, CheckStorageClassRef, "spec.storageClassName", model.StorageClassGK, "", sc)
}

// legacyIngressGK is the Ingress served before networking.k8s.io (removed
// in 1.22). Old charts still carry it, and networking.k8s.io/v1beta1.
var legacyIngressGK = schema.GroupKind{Group: "extensions", Kind: "Ingress"}

// ingressV1beta1 reads the v1beta1 shape: serviceName/servicePort and
// spec.backend.
func (e *extractor) ingressV1beta1(o *model.Object) {
	if cls, ok, _ := unstructured.NestedString(o.Raw, "spec", "ingressClassName"); ok {
		e.name(o, CheckIngressClassRef, "spec.ingressClassName", model.IngressClassGK, "", cls)
	}
	backend := func(path string, b map[string]interface{}) {
		name, _ := b["serviceName"].(string)
		if name == "" {
			return
		}
		r := model.Reference{Check: CheckIngressBackend, Owner: o, FieldPath: path, Target: model.ServiceGK,
			Namespace: o.Namespace, Name: name}
		switch p := b["servicePort"].(type) {
		case string:
			v := intstr.Parse(p)
			r.Port = &v
		case int64:
			v := intstr.FromInt32(int32(p))
			r.Port = &v
		case float64:
			v := intstr.FromInt32(int32(p))
			r.Port = &v
		}
		e.add(r)
	}
	if b, ok, _ := unstructured.NestedMap(o.Raw, "spec", "backend"); ok {
		backend("spec.backend", b)
	}
	rules, _, _ := unstructured.NestedSlice(o.Raw, "spec", "rules")
	for i, rule := range rules {
		rm, _ := rule.(map[string]interface{})
		paths, _, _ := unstructured.NestedSlice(rm, "http", "paths")
		for j, p := range paths {
			pm, _ := p.(map[string]interface{})
			if b, ok := pm["backend"].(map[string]interface{}); ok {
				backend(fmt.Sprintf("spec.rules[%d].http.paths[%d].backend", i, j), b)
			}
		}
	}
}

func (e *extractor) ingress(o *model.Object) {
	if strings.HasSuffix(o.APIVersion, "/v1beta1") {
		e.ingressV1beta1(o)
		return
	}
	var ing networkingv1.Ingress
	if err := convert(o.Raw, &ing); err != nil {
		e.warn(o, err)
		return
	}
	if ing.Spec.IngressClassName != nil {
		e.name(o, CheckIngressClassRef, "spec.ingressClassName", model.IngressClassGK, "", *ing.Spec.IngressClassName)
	}
	backend := func(path string, b *networkingv1.IngressBackend) {
		if b == nil || b.Service == nil || b.Service.Name == "" {
			return // resource backends are not Services
		}
		r := model.Reference{Check: CheckIngressBackend, Owner: o, FieldPath: path + ".service", Target: model.ServiceGK,
			Namespace: o.Namespace, Name: b.Service.Name}
		switch {
		case b.Service.Port.Name != "":
			p := intstr.FromString(b.Service.Port.Name)
			r.Port = &p
		case b.Service.Port.Number != 0:
			p := intstr.FromInt32(b.Service.Port.Number)
			r.Port = &p
		}
		e.add(r)
	}
	backend("spec.defaultBackend", ing.Spec.DefaultBackend)
	for i, rule := range ing.Spec.Rules {
		if rule.HTTP == nil {
			continue
		}
		for j := range rule.HTTP.Paths {
			backend(fmt.Sprintf("spec.rules[%d].http.paths[%d].backend", i, j), &rule.HTTP.Paths[j].Backend)
		}
	}
}

func (e *extractor) roleBinding(o *model.Object) {
	kind, _, _ := unstructured.NestedString(o.Raw, "roleRef", "kind")
	name, _, _ := unstructured.NestedString(o.Raw, "roleRef", "name")
	switch kind {
	case "ClusterRole":
		e.name(o, CheckRoleRef, "roleRef", model.ClusterRoleGK, "", name)
	case "Role":
		e.name(o, CheckRoleRef, "roleRef", model.RoleGK, o.Namespace, name)
	}
}

func (e *extractor) serviceAccount(o *model.Object) {
	list, _, _ := unstructured.NestedSlice(o.Raw, "imagePullSecrets")
	for i, v := range list {
		if m, ok := v.(map[string]interface{}); ok {
			name, _ := m["name"].(string)
			e.pullSecret(o, fmt.Sprintf("imagePullSecrets[%d].name", i), o.Namespace, name)
		}
	}
}
