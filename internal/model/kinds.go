package model

import "k8s.io/apimachinery/pkg/runtime/schema"

func gk(group, kind string) schema.GroupKind { return schema.GroupKind{Group: group, Kind: kind} }

// Group/kinds the built-in checks know about.
var (
	PodGK                = gk("", "Pod")
	NodeGK               = gk("", "Node")
	NamespaceGK          = gk("", "Namespace")
	ServiceGK            = gk("", "Service")
	ServiceAccountGK     = gk("", "ServiceAccount")
	SecretGK             = gk("", "Secret")
	ConfigMapGK          = gk("", "ConfigMap")
	PVCGK                = gk("", "PersistentVolumeClaim")
	PVGK                 = gk("", "PersistentVolume")
	DeploymentGK         = gk("apps", "Deployment")
	StatefulSetGK        = gk("apps", "StatefulSet")
	DaemonSetGK          = gk("apps", "DaemonSet")
	ReplicaSetGK         = gk("apps", "ReplicaSet")
	RCGK                 = gk("", "ReplicationController")
	JobGK                = gk("batch", "Job")
	CronJobGK            = gk("batch", "CronJob")
	NetworkPolicyGK      = gk("networking.k8s.io", "NetworkPolicy")
	IngressGK            = gk("networking.k8s.io", "Ingress")
	IngressClassGK       = gk("networking.k8s.io", "IngressClass")
	PDBGK                = gk("policy", "PodDisruptionBudget")
	StorageClassGK       = gk("storage.k8s.io", "StorageClass")
	PriorityClassGK      = gk("scheduling.k8s.io", "PriorityClass")
	RuntimeClassGK       = gk("node.k8s.io", "RuntimeClass")
	RoleGK               = gk("rbac.authorization.k8s.io", "Role")
	ClusterRoleGK        = gk("rbac.authorization.k8s.io", "ClusterRole")
	RoleBindingGK        = gk("rbac.authorization.k8s.io", "RoleBinding")
	ClusterRoleBindingGK = gk("rbac.authorization.k8s.io", "ClusterRoleBinding")
	CRDGK                = gk("apiextensions.k8s.io", "CustomResourceDefinition")
)

// KindInfo describes a built-in kind.
type KindInfo struct {
	GK         schema.GroupKind
	Version    string
	Resource   string
	Namespaced bool
	// MetadataOnly kinds are listed without their content. Secret and
	// ConfigMap data must never be read; Roles are only needed by name.
	MetadataOnly bool
}

// BuiltinKinds are the kinds the built-in checks read, as owners or targets.
var BuiltinKinds = []KindInfo{
	{PodGK, "v1", "pods", true, false},
	{NodeGK, "v1", "nodes", false, false},
	{NamespaceGK, "v1", "namespaces", false, false},
	{ServiceGK, "v1", "services", true, false},
	{ServiceAccountGK, "v1", "serviceaccounts", true, false},
	{SecretGK, "v1", "secrets", true, true},
	{ConfigMapGK, "v1", "configmaps", true, true},
	{PVCGK, "v1", "persistentvolumeclaims", true, false},
	{PVGK, "v1", "persistentvolumes", false, false},
	{DeploymentGK, "v1", "deployments", true, false},
	{StatefulSetGK, "v1", "statefulsets", true, false},
	{DaemonSetGK, "v1", "daemonsets", true, false},
	{ReplicaSetGK, "v1", "replicasets", true, false},
	{RCGK, "v1", "replicationcontrollers", true, false},
	{JobGK, "v1", "jobs", true, false},
	{CronJobGK, "v1", "cronjobs", true, false},
	{NetworkPolicyGK, "v1", "networkpolicies", true, false},
	{IngressGK, "v1", "ingresses", true, false},
	{IngressClassGK, "v1", "ingressclasses", false, true},
	{PDBGK, "v1", "poddisruptionbudgets", true, false},
	{StorageClassGK, "v1", "storageclasses", false, true},
	{PriorityClassGK, "v1", "priorityclasses", false, true},
	{RuntimeClassGK, "v1", "runtimeclasses", false, true},
	{RoleGK, "v1", "roles", true, true},
	{ClusterRoleGK, "v1", "clusterroles", false, true},
	{RoleBindingGK, "v1", "rolebindings", true, false},
	{ClusterRoleBindingGK, "v1", "clusterrolebindings", false, false},
}

// LegacyGroups maps API groups that were retired to the group their kinds
// moved to. Old ownerReferences still name the retired group.
var LegacyGroups = map[schema.GroupKind]string{
	{Group: "extensions", Kind: "Deployment"}: "apps",
	{Group: "extensions", Kind: "ReplicaSet"}: "apps",
	{Group: "extensions", Kind: "DaemonSet"}:  "apps",
	{Group: "extensions", Kind: "Ingress"}:    "networking.k8s.io",
}

// Canonical maps a kind served under a retired group to its current group
// (extensions/Deployment to apps/Deployment); other kinds are returned as is.
func Canonical(k schema.GroupKind) schema.GroupKind {
	if g, legacy := LegacyGroups[k]; legacy {
		k.Group = g
	}
	return k
}

// Namespaced reports whether a built-in kind is namespaced. The second
// result is false for kinds the table does not know.
func Namespaced(k schema.GroupKind) (namespaced, known bool) {
	for _, ki := range BuiltinKinds {
		if ki.GK == k {
			return ki.Namespaced, true
		}
	}
	if k == CRDGK {
		return false, true
	}
	if g, legacy := LegacyGroups[k]; legacy {
		return Namespaced(schema.GroupKind{Group: g, Kind: k.Kind})
	}
	return false, false
}

// InfraKinds are provided by the cluster rather than by application
// manifests. With manifests alone a miss on them cannot be judged.
var InfraKinds = map[schema.GroupKind]bool{
	NodeGK: true, NamespaceGK: true, StorageClassGK: true, PriorityClassGK: true,
	RuntimeClassGK: true, IngressClassGK: true, ClusterRoleGK: true, PVGK: true,
}

// PodTemplatePath returns where a workload kind keeps its pod template
// ("spec", "template" for most), or nil if the kind has none. For Pods the
// object itself is the template and the path is empty but non-nil.
func PodTemplatePath(k schema.GroupKind) []string {
	if g, legacy := LegacyGroups[k]; legacy {
		k.Group = g // extensions/v1beta1 Deployments, DaemonSets, ReplicaSets
	}
	switch k {
	case PodGK:
		return []string{}
	case DeploymentGK, StatefulSetGK, DaemonSetGK, ReplicaSetGK, RCGK, JobGK:
		return []string{"spec", "template"}
	case CronJobGK:
		return []string{"spec", "jobTemplate", "spec", "template"}
	}
	return nil
}
