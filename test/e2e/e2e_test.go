/*
Copyright 2026 Ansible.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/ansible/apme-operator/test/utils"
)

// namespace where the project is deployed in
const namespace = "apme-operator-system"

// serviceAccountName created for the project
const serviceAccountName = "apme-operator-controller-manager"

// metricsServiceName is the name of the metrics service of the project
const metricsServiceName = "apme-operator-controller-manager-metrics-service"

// metricsRoleBindingName is the name of the RBAC that will be created to allow get the metrics data
const metricsRoleBindingName = "apme-operator-metrics-binding"

var _ = Describe("Manager", Ordered, func() {
	var controllerPodName string

	// Before running the tests, set up the environment by creating the namespace,
	// enforce the restricted security policy to the namespace, installing CRDs,
	// and deploying the controller.
	BeforeAll(func() {
		By("creating manager namespace")
		cmd := exec.Command("kubectl", "create", "ns", namespace)
		_, err := utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to create namespace")

		By("labeling the namespace to enforce the restricted security policy")
		cmd = exec.Command("kubectl", "label", "--overwrite", "ns", namespace,
			"pod-security.kubernetes.io/enforce=restricted")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to label namespace with restricted policy")

		By("installing CRDs")
		cmd = exec.Command("make", "install")
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to install CRDs")

		By("deploying the controller-manager")
		cmd = exec.Command("make", "deploy", fmt.Sprintf("IMG=%s", projectImage))
		_, err = utils.Run(cmd)
		Expect(err).NotTo(HaveOccurred(), "Failed to deploy the controller-manager")
	})

	// After all tests have been executed, clean up by undeploying the controller, uninstalling CRDs,
	// and deleting the namespace.
	AfterAll(func() {
		By("cleaning up the curl pod for metrics")
		cmd := exec.Command("kubectl", "delete", "pod", "curl-metrics", "-n", namespace)
		_, _ = utils.Run(cmd)

		By("undeploying the controller-manager")
		cmd = exec.Command("make", "undeploy")
		_, _ = utils.Run(cmd)

		By("uninstalling CRDs")
		cmd = exec.Command("make", "uninstall")
		_, _ = utils.Run(cmd)

		By("removing manager namespace")
		cmd = exec.Command("kubectl", "delete", "ns", namespace)
		_, _ = utils.Run(cmd)
	})

	// After each test, check for failures and collect logs, events,
	// and pod descriptions for debugging.
	AfterEach(func() {
		specReport := CurrentSpecReport()
		if specReport.Failed() {
			By("Fetching controller manager pod logs")
			cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
			controllerLogs, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Controller logs:\n %s", controllerLogs)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Controller logs: %s", err)
			}

			By("Fetching Kubernetes events")
			cmd = exec.Command("kubectl", "get", "events", "-n", namespace, "--sort-by=.lastTimestamp")
			eventsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Kubernetes events:\n%s", eventsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get Kubernetes events: %s", err)
			}

			By("Fetching curl-metrics logs")
			cmd = exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
			metricsOutput, err := utils.Run(cmd)
			if err == nil {
				_, _ = fmt.Fprintf(GinkgoWriter, "Metrics logs:\n %s", metricsOutput)
			} else {
				_, _ = fmt.Fprintf(GinkgoWriter, "Failed to get curl-metrics logs: %s", err)
			}

			By("Fetching controller manager pod description")
			cmd = exec.Command("kubectl", "describe", "pod", controllerPodName, "-n", namespace)
			podDescription, err := utils.Run(cmd)
			if err == nil {
				fmt.Println("Pod description:\n", podDescription)
			} else {
				fmt.Println("Failed to describe controller pod")
			}

			By("Fetching APME operand diagnostics")
			for _, args := range [][]string{
				{"get", "apme", "-n", operandNamespace, "-o", "yaml"},
				{"get", "pods", "-n", operandNamespace, "-o", "wide"},
				{"describe", "pods", "-n", operandNamespace},
				{"get", "events", "-n", operandNamespace, "--sort-by=.lastTimestamp"},
				{"get", "pvc", "-n", operandNamespace},
				{"logs", "-n", operandNamespace, "deployment/" + operandName, "--all-containers=true", "--tail=100"},
			} {
				cmd = exec.Command("kubectl", args...)
				if output, err := utils.Run(cmd); err == nil {
					_, _ = fmt.Fprintf(GinkgoWriter, "kubectl %s:\n%s\n", strings.Join(args, " "), output)
				}
			}
		}
	})

	SetDefaultEventuallyTimeout(2 * time.Minute)
	SetDefaultEventuallyPollingInterval(time.Second)

	Context("Manager", func() {
		It("should run successfully", func() {
			By("validating that the controller-manager pod is running as expected")
			verifyControllerUp := func(g Gomega) {
				// Get the name of the controller-manager pod
				cmd := exec.Command("kubectl", "get",
					"pods", "-l", "control-plane=controller-manager",
					"-o", "go-template={{ range .items }}"+
						"{{ if not .metadata.deletionTimestamp }}"+
						"{{ .metadata.name }}"+
						"{{ \"\\n\" }}{{ end }}{{ end }}",
					"-n", namespace,
				)

				podOutput, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred(), "Failed to retrieve controller-manager pod information")
				podNames := utils.GetNonEmptyLines(podOutput)
				g.Expect(podNames).To(HaveLen(1), "expected 1 controller pod running")
				controllerPodName = podNames[0]
				g.Expect(controllerPodName).To(ContainSubstring("controller-manager"))

				// Validate the pod's status
				cmd = exec.Command("kubectl", "get",
					"pods", controllerPodName, "-o", "jsonpath={.status.phase}",
					"-n", namespace,
				)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Running"), "Incorrect controller-manager pod status")
			}
			Eventually(verifyControllerUp).Should(Succeed())
		})

		It("should ensure the metrics endpoint is serving metrics", func() {
			By("creating a ClusterRoleBinding for the service account to allow access to metrics")
			cmd := exec.Command("kubectl", "create", "clusterrolebinding", metricsRoleBindingName,
				"--clusterrole=apme-operator-metrics-reader",
				fmt.Sprintf("--serviceaccount=%s:%s", namespace, serviceAccountName),
			)
			_, err := utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create ClusterRoleBinding")

			By("validating that the metrics service is available")
			cmd = exec.Command("kubectl", "get", "service", metricsServiceName, "-n", namespace)
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Metrics service should exist")

			By("getting the service account token")
			token, err := serviceAccountToken()
			Expect(err).NotTo(HaveOccurred())
			Expect(token).NotTo(BeEmpty())

			By("waiting for the metrics endpoint to be ready")
			verifyMetricsEndpointReady := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "endpoints", metricsServiceName, "-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(ContainSubstring("8443"), "Metrics endpoint is not ready")
			}
			Eventually(verifyMetricsEndpointReady).Should(Succeed())

			By("verifying that the controller manager is serving the metrics server")
			verifyMetricsServerStarted := func(g Gomega) {
				cmd := exec.Command("kubectl", "logs", controllerPodName, "-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(ContainSubstring("controller-runtime.metrics\tServing metrics server"),
					"Metrics server not yet started")
			}
			Eventually(verifyMetricsServerStarted).Should(Succeed())

			By("creating the curl-metrics pod to access the metrics endpoint")
			cmd = exec.Command("kubectl", "run", "curl-metrics", "--restart=Never",
				"--namespace", namespace,
				"--image=curlimages/curl:latest",
				"--overrides",
				fmt.Sprintf(`{
					"spec": {
						"containers": [{
							"name": "curl",
							"image": "curlimages/curl:latest",
							"command": ["/bin/sh", "-c"],
							"args": ["curl -v -k -H 'Authorization: Bearer %s' https://%s.%s.svc.cluster.local:8443/metrics"],
							"securityContext": {
								"allowPrivilegeEscalation": false,
								"capabilities": {
									"drop": ["ALL"]
								},
								"runAsNonRoot": true,
								"runAsUser": 1000,
								"seccompProfile": {
									"type": "RuntimeDefault"
								}
							}
						}],
						"serviceAccount": "%s"
					}
				}`, token, metricsServiceName, namespace, serviceAccountName))
			_, err = utils.Run(cmd)
			Expect(err).NotTo(HaveOccurred(), "Failed to create curl-metrics pod")

			By("waiting for the curl-metrics pod to complete.")
			verifyCurlUp := func(g Gomega) {
				cmd := exec.Command("kubectl", "get", "pods", "curl-metrics",
					"-o", "jsonpath={.status.phase}",
					"-n", namespace)
				output, err := utils.Run(cmd)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(output).To(Equal("Succeeded"), "curl pod in wrong status")
			}
			Eventually(verifyCurlUp, 5*time.Minute).Should(Succeed())

			By("getting the metrics by checking curl-metrics logs")
			metricsOutput := getMetricsOutput()
			Expect(metricsOutput).To(ContainSubstring(
				"controller_runtime_reconcile_total",
			))
		})

		// +kubebuilder:scaffold:e2e-webhooks-checks
	})

	Context("Apme operand reconciliation", func() {
		It("reconciles a managed Postgres Apme CR in a restricted namespace", func() {
			By("creating a restricted operand namespace")
			_, err := runKubectl("create", "namespace", operandNamespace)
			Expect(err).NotTo(HaveOccurred(), "Failed to create operand namespace")
			_, err = runKubectl("label", "--overwrite", "namespace", operandNamespace,
				"pod-security.kubernetes.io/enforce=restricted",
				"pod-security.kubernetes.io/enforce-version=latest",
				"pod-security.kubernetes.io/warn=restricted",
				"pod-security.kubernetes.io/audit=restricted",
			)
			Expect(err).NotTo(HaveOccurred(), "Failed to label operand namespace restricted")
			DeferCleanup(func() {
				_, _ = runKubectl("delete", "namespace", operandNamespace, "--ignore-not-found", "--wait=false")
				_, _ = runKubectl("delete", "pv", pvSessions, pvProxyCache, pvPostgres, "--ignore-not-found")
				_, _ = runKubectl("delete", "storageclass", e2eStorageClass, "--ignore-not-found")
			})

			By("preparing static hostPath PVs for the operator-created PVCs")
			node, err := kindNodeName()
			Expect(err).NotTo(HaveOccurred())
			Expect(prepareNodeDir(node, hostPathSessions, 1001)).To(Succeed())
			Expect(prepareNodeDir(node, hostPathProxyCache, 1001)).To(Succeed())
			Expect(prepareNodeDir(node, hostPathPostgres, 26)).To(Succeed())
			Expect(applyManifest(e2eStorageManifest())).To(Succeed())
			Expect(applyManifest(e2ePVManifest())).To(Succeed())

			By("applying the Apme custom resource")
			Expect(applyManifest(e2eApmeManifest())).To(Succeed())

			By("verifying Deployment, StatefulSet, PVCs, and Services are reconciled")
			for _, args := range [][]string{
				{"get", "deployment", operandName, "-n", operandNamespace},
				{"get", "statefulset", operandName + "-postgres", "-n", operandNamespace},
				{"get", "service", operandName + "-engine", "-n", operandNamespace},
				{"get", "service", operandName + "-gateway", "-n", operandNamespace},
				{"get", "service", operandName + "-postgres", "-n", operandNamespace},
				{"get", "pvc", operandName + "-sessions", "-n", operandNamespace},
				{"get", "pvc", operandName + "-proxy-cache", "-n", operandNamespace},
				{"get", "pvc", postgresPVCName, "-n", operandNamespace},
			} {
				Eventually(func(g Gomega) {
					_, err := runKubectl(args...)
					g.Expect(err).NotTo(HaveOccurred())
				}, 3*time.Minute, 2*time.Second).Should(Succeed(), "expected kubectl %s to succeed", strings.Join(args, " "))
			}

			By("verifying vanilla Kubernetes pod security context defaults")
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "deployment", operandName, "-n", operandNamespace, "-o", podSecurityJSONPath)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(strings.Fields(out)).To(Equal([]string{"true", "1001", "1001", "1001", "false"}))
			}, 2*time.Minute, 2*time.Second).Should(Succeed())
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "statefulset", operandName+"-postgres",
					"-n", operandNamespace, "-o", podSecurityJSONPath)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(strings.Fields(out)).To(Equal([]string{"true", "26", "26", "26", "false"}))
			}, 2*time.Minute, 2*time.Second).Should(Succeed())

			By("waiting for operator-created PVCs to bind")
			for _, pvc := range []string{operandName + "-sessions", operandName + "-proxy-cache", postgresPVCName} {
				Eventually(func(g Gomega) {
					out, err := runKubectl("get", "pvc", pvc, "-n", operandNamespace, "-o", "jsonpath={.status.phase}")
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(strings.TrimSpace(out)).To(Equal("Bound"))
				}, 3*time.Minute, 2*time.Second).Should(Succeed(), "PVC %s did not bind", pvc)
			}

			By("verifying the operator-created PVCs are writable")
			Expect(applyManifest(e2ePVCWriterManifest())).To(Succeed())
			DeferCleanup(func() {
				_, _ = runKubectl("delete", "pod", operandName+"-pvc-writer", "-n", operandNamespace, "--ignore-not-found")
			})
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "pod", operandName+"-pvc-writer", "-n", operandNamespace,
					"-o", "jsonpath={.status.phase}")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(strings.TrimSpace(out)).To(Equal("Succeeded"))
			}, 5*time.Minute, 2*time.Second).Should(Succeed(), "PVC writer pod did not succeed")
			writerLogs, err := runKubectl("logs", operandName+"-pvc-writer", "-n", operandNamespace)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Count(writerLogs, "pvc-writable")).To(Equal(2))

			By("waiting for the APME Deployment and managed Postgres StatefulSet to become ready")
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "deployment", operandName, "-n", operandNamespace,
					"-o", deploymentRolloutJSONPath)
				g.Expect(err).NotTo(HaveOccurred())
				fields := strings.Fields(out)
				g.Expect(fields).To(HaveLen(4))
				g.Expect(fields[0]).To(Equal(fields[1]))
				g.Expect(fields[2]).To(Equal("1"))
				g.Expect(fields[3]).To(Equal("1"))
			}, 12*time.Minute, 3*time.Second).Should(Succeed(), "APME Deployment did not become ready")
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "statefulset", operandName+"-postgres", "-n", operandNamespace, "-o",
					`jsonpath={.status.readyReplicas}`)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(strings.TrimSpace(out)).To(Equal("1"))
			}, 12*time.Minute, 3*time.Second).Should(Succeed(), "Postgres StatefulSet did not become ready")

			By("verifying APME pods are Ready under restricted Pod Security")
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "pods", "-n", operandNamespace,
					"-l", "app.kubernetes.io/instance="+operandName, "-o", podReadyJSONPath)
				g.Expect(err).NotTo(HaveOccurred())
				lines := utils.GetNonEmptyLines(strings.TrimSpace(out))
				g.Expect(len(lines)).To(BeNumerically(">=", 2))
				for _, line := range lines {
					fields := strings.Fields(line)
					g.Expect(fields).To(HaveLen(3), "pod line %q", line)
					g.Expect(fields[1]).To(Equal("Running"), "pod %s phase", fields[0])
					g.Expect(fields[2]).To(Equal("True"), "pod %s Ready condition", fields[0])
				}
			}, 12*time.Minute, 3*time.Second).Should(Succeed())

			By("verifying Apme status reports Ready")
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "apme", operandName, "-n", operandNamespace, "-o",
					`jsonpath={.status.conditions[?(@.type=="Ready")].status}{" "}{.status.database}`)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(strings.Fields(out)).To(Equal([]string{"True", "Managed"}))
			}, 3*time.Minute, 2*time.Second).Should(Succeed(), "Apme status did not become Ready")
		})
	})

	Context("OpenShift API branch", Label("openshift"), func() {
		It("reconciles a Route and keeps SCC-managed fields unset", func() {
			if os.Getenv("APME_OPENSHIFT_E2E") != "1" {
				Skip("set APME_OPENSHIFT_E2E=1 on the disposable cluster with Route and SCC APIs")
			}
			By("creating a Route-enabled Apme CR with external database access")
			ns := "apme-openshift"
			_, err := runKubectl("create", "namespace", ns)
			Expect(err).NotTo(HaveOccurred(), "Failed to create OpenShift test namespace")
			DeferCleanup(func() {
				_, _ = runKubectl("delete", "namespace", ns, "--ignore-not-found", "--wait=false")
			})

			dbSecret := ns + "-db"
			Expect(applyManifest(fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata:
  name: %s
  namespace: %s
stringData:
  database-url: postgresql+asyncpg://apme:apme@db.example.com:5432/apme?sslmode=disable
`, dbSecret, ns))).To(Succeed())

			Expect(applyManifest(fmt.Sprintf(`apiVersion: apme.ansible.com/v1alpha1
kind: Apme
metadata:
  name: apme-openshift
  namespace: %s
spec:
  components:
    ui: false
  database:
    connectionSecretRef:
      name: %s
  exposure:
    apiBaseURL: https://apme-openshift.apps.example.com
    route:
      enabled: true
`, ns, dbSecret))).To(Succeed())

			By("waiting for the controller to create the workload and Route")
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "deployment", "apme-openshift", "-n", ns, "-o", podSecurityJSONPath)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(strings.Split(out, " ")).To(Equal([]string{"", "", "", "", "false"}),
					"only automountServiceAccountToken should have a value")
			}, 2*time.Minute, 2*time.Second).Should(Succeed())
			Eventually(func(g Gomega) {
				out, err := runKubectl("get", "route", "apme-openshift-api", "-n", ns, "-o", "jsonpath={.spec.host}")
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(strings.TrimSpace(out)).To(Equal("apme-openshift.apps.example.com"))
			}, 2*time.Minute, 2*time.Second).Should(Succeed())
		})
	})
})

const (
	operandNamespace = "apme-e2e"
	operandName      = "apme-e2e"
	e2eStorageClass  = "apme-e2e"

	pvSessions      = "pv-apme-e2e-sessions"
	pvProxyCache    = "pv-apme-e2e-proxy-cache"
	pvPostgres      = "pv-apme-e2e-postgres"
	postgresPVCName = "data-apme-e2e-postgres-0"

	hostPathSessions   = "/var/tmp/apme-e2e/sessions"
	hostPathProxyCache = "/var/tmp/apme-e2e/proxy-cache"
	hostPathPostgres   = "/var/tmp/apme-e2e/postgres"

	podSecurityJSONPath = `jsonpath={.spec.template.spec.securityContext.runAsNonRoot}` +
		`{" "}{.spec.template.spec.securityContext.runAsUser}` +
		`{" "}{.spec.template.spec.securityContext.runAsGroup}` +
		`{" "}{.spec.template.spec.securityContext.fsGroup}` +
		`{" "}{.spec.template.spec.automountServiceAccountToken}`
	deploymentRolloutJSONPath = `jsonpath={.metadata.generation}{" "}` +
		`{.status.observedGeneration}{" "}{.status.updatedReplicas}{" "}{.status.readyReplicas}`
	podReadyJSONPath = `jsonpath={range .items[*]}{.metadata.name}{" "}{.status.phase}{" "}` +
		`{range .status.conditions[?(@.type=="Ready")]}{.status}{end}{"\n"}{end}`
)

func runKubectl(args ...string) (string, error) {
	cmd := exec.Command("kubectl", args...)
	return utils.Run(cmd)
}

func applyManifest(content string) error {
	cmd := exec.Command("kubectl", "apply", "-f", "-")
	cmd.Stdin = strings.NewReader(content)
	_, err := utils.Run(cmd)
	return err
}

func kindNodeName() (string, error) {
	cluster := os.Getenv("KIND_CLUSTER")
	if cluster == "" {
		cluster = "kind"
	}
	cmd := exec.Command("kind", "get", "nodes", "--name", cluster)
	out, err := utils.Run(cmd)
	if err != nil {
		return "", err
	}
	nodes := utils.GetNonEmptyLines(strings.TrimSpace(out))
	if len(nodes) == 0 {
		return "", fmt.Errorf("kind returned no nodes for cluster %q", cluster)
	}
	return nodes[0], nil
}

func prepareNodeDir(node, path string, uid int64) error {
	script := fmt.Sprintf("mkdir -p %s && chown %d:%d %s && chmod 0775 %s", path, uid, uid, path, path)
	cmd := exec.Command("docker", "exec", node, "/bin/sh", "-c", script)
	_, err := utils.Run(cmd)
	return err
}

func e2eStorageManifest() string {
	return fmt.Sprintf(`apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: %s
provisioner: kubernetes.io/no-provisioner
volumeBindingMode: Immediate
reclaimPolicy: Retain
`, e2eStorageClass)
}

func e2ePVManifest() string {
	volumes := []struct {
		pv, pvc, path string
	}{
		{pvSessions, operandName + "-sessions", hostPathSessions},
		{pvProxyCache, operandName + "-proxy-cache", hostPathProxyCache},
		{pvPostgres, postgresPVCName, hostPathPostgres},
	}
	var b strings.Builder
	for _, v := range volumes {
		fmt.Fprintf(&b, `---
apiVersion: v1
kind: PersistentVolume
metadata:
  name: %s
spec:
  capacity:
    storage: 1Gi
  accessModes:
  - ReadWriteOnce
  persistentVolumeReclaimPolicy: Retain
  storageClassName: %s
  claimRef:
    namespace: %s
    name: %s
  hostPath:
    path: %s
    type: DirectoryOrCreate
`, v.pv, e2eStorageClass, operandNamespace, v.pvc, v.path)
	}
	return b.String()
}

func e2eApmeManifest() string {
	return fmt.Sprintf(`apiVersion: apme.ansible.com/v1alpha1
kind: Apme
metadata:
  name: %s
  namespace: %s
spec:
  version: "2026.12.2"
  replicas: 1
  components:
    gitleaks: false
    collectionHealth: false
    depAudit: false
    ui: false
  storage:
    sessions:
      size: 1Gi
      storageClass: %s
    proxyCache:
      size: 1Gi
      storageClass: %s
  database:
    postgres:
      storage:
        size: 1Gi
        storageClass: %s
  abbenay:
    enabled: false
`, operandName, operandNamespace, e2eStorageClass, e2eStorageClass, e2eStorageClass)
}

func e2ePVCWriterManifest() string {
	return fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata:
  name: %s-pvc-writer
  namespace: %s
spec:
  restartPolicy: Never
  securityContext:
    runAsNonRoot: true
    runAsUser: 1001
    runAsGroup: 1001
    fsGroup: 1001
    seccompProfile:
      type: RuntimeDefault
  containers:
  - name: writer
    image: busybox:1.36
    command:
    - /bin/sh
    - -c
    - >-
      set -eu; echo pvc-writable > /sessions/.write-test;
      cat /sessions/.write-test; echo pvc-writable > /cache/.write-test;
      cat /cache/.write-test
    securityContext:
      allowPrivilegeEscalation: false
      capabilities:
        drop: ["ALL"]
    volumeMounts:
    - name: sessions
      mountPath: /sessions
    - name: cache
      mountPath: /cache
  volumes:
  - name: sessions
    persistentVolumeClaim:
      claimName: %s-sessions
  - name: cache
    persistentVolumeClaim:
      claimName: %s-proxy-cache
`, operandName, operandNamespace, operandName, operandName)
}

// serviceAccountToken returns a token for the specified service account in the given namespace.
// It uses the Kubernetes TokenRequest API to generate a token by directly sending a request
// and parsing the resulting token from the API response.
func serviceAccountToken() (string, error) {
	const tokenRequestRawString = `{
		"apiVersion": "authentication.k8s.io/v1",
		"kind": "TokenRequest"
	}`

	// Temporary file to store the token request
	secretName := fmt.Sprintf("%s-token-request", serviceAccountName)
	tokenRequestFile := filepath.Join("/tmp", secretName)
	err := os.WriteFile(tokenRequestFile, []byte(tokenRequestRawString), os.FileMode(0o644))
	if err != nil {
		return "", err
	}

	var out string
	verifyTokenCreation := func(g Gomega) {
		// Execute kubectl command to create the token
		cmd := exec.Command("kubectl", "create", "--raw", fmt.Sprintf(
			"/api/v1/namespaces/%s/serviceaccounts/%s/token",
			namespace,
			serviceAccountName,
		), "-f", tokenRequestFile)

		output, err := cmd.CombinedOutput()
		g.Expect(err).NotTo(HaveOccurred())

		// Parse the JSON output to extract the token
		var token tokenRequest
		err = json.Unmarshal(output, &token)
		g.Expect(err).NotTo(HaveOccurred())

		out = token.Status.Token
	}
	Eventually(verifyTokenCreation).Should(Succeed())

	return out, err
}

// getMetricsOutput retrieves and returns the logs from the curl pod used to access the metrics endpoint.
func getMetricsOutput() string {
	By("getting the curl-metrics logs")
	cmd := exec.Command("kubectl", "logs", "curl-metrics", "-n", namespace)
	metricsOutput, err := utils.Run(cmd)
	Expect(err).NotTo(HaveOccurred(), "Failed to retrieve logs from curl pod")
	Expect(metricsOutput).To(ContainSubstring("< HTTP/1.1 200 OK"))
	return metricsOutput
}

// tokenRequest is a simplified representation of the Kubernetes TokenRequest API response,
// containing only the token field that we need to extract.
type tokenRequest struct {
	Status struct {
		Token string `json:"token"`
	} `json:"status"`
}
