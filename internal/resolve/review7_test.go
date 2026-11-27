package resolve_test

import (
	"testing"

	"github.com/mrthankyou/kubectl-dangling/internal/resolve"
	"github.com/mrthankyou/kubectl-dangling/internal/testutil"
)

// Manifests-mode heuristics must not hide mistakes the manifests prove.
func TestRegressionElsewhereKeepsProvenMistakes(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
	}{
		{"Service in the wrong namespace", `
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web}}
` + deploy("web", "default", "{app: web}", ""), []string{"BROKEN service-selector Service/shop/web spec.selector"}},
		{"a custom resource that shares a name is not an operator", `
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: web, namespace: shop}
spec: {secretName: web-tls}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: shop}
spec: {selector: {app: web, tier: fronted}}
` + deploy("web", "shop", "{app: web, tier: frontend}", ""), []string{"BROKEN service-selector Service/shop/web spec.selector"}},
		{"strimzi cluster label still names its operator", `
apiVersion: kafka.strimzi.io/v1beta2
kind: Kafka
metadata: {name: events, namespace: kafka}
---
apiVersion: v1
kind: Service
metadata: {name: bootstrap, namespace: kafka}
spec: {selector: {strimzi.io/cluster: events, strimzi.io/kind: Kafka}}
` + deploy("web", "kafka", "{app: web}", ""), []string{"INFO service-selector Service/kafka/bootstrap spec.selector"}},
		{"alertmanager label still names its operator", `
apiVersion: monitoring.coreos.com/v1
kind: Alertmanager
metadata: {name: main, namespace: monitoring}
---
apiVersion: v1
kind: Service
metadata: {name: am, namespace: monitoring}
spec: {selector: {app.kubernetes.io/name: alertmanager, alertmanager: main}}
` + deploy("web", "monitoring", "{app: web}", ""), []string{"INFO service-selector Service/monitoring/am spec.selector"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expect(t, run(t, testutil.Manifests(t, tt.yaml), resolve.Options{}), tt.want...)
		})
	}
}
