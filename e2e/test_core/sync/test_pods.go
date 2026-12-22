package test_core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/loft-sh/e2e-framework/pkg/setup/cluster"
	loftlog "github.com/loft-sh/log"
	connectcmd "github.com/loft-sh/vcluster/cmd/vclusterctl/cmd"
	"github.com/loft-sh/vcluster/e2e/constants"
	"github.com/loft-sh/vcluster/e2e/labels"
	"github.com/loft-sh/vcluster/pkg/cli"
	cliconfig "github.com/loft-sh/vcluster/pkg/cli/config"
	"github.com/loft-sh/vcluster/pkg/cli/flags"
	podtranslate "github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
	"github.com/loft-sh/vcluster/pkg/util/podhelper"
	"github.com/loft-sh/vcluster/pkg/util/random"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
)

const (
	testingContainerName  = "nginx"
	testingContainerImage = "nginxinc/nginx-unprivileged:stable-alpine3.20-slim"
	ipRegExp              = "(([0-9]|[1-9][0-9]|1[0-9]{2}|2[0-4][0-9]|25[0-5]).){3}([0-9]|[1-9][0-9]|1[0-9]{2}|2[0-4][0-9]|25[0-5])"
	initialNsLabelKey     = "testing-ns-label"
	initialNsLabelValue   = "testing-ns-label-value"
)

// PodSyncSpec registers the spec.
func PodSyncSpec() {
	Describe("Pod sync from vCluster to host",
		labels.Core, labels.Pods, labels.Sync,
		func() {
			var (
				hostClient     kubernetes.Interface
				vClusterClient kubernetes.Interface
				hostConfig     *rest.Config
				vClusterName   string
			)

			BeforeEach(func(ctx context.Context) {
				hostClient = cluster.KubeClientFrom(ctx, constants.GetHostClusterName())
				Expect(hostClient).NotTo(BeNil())
				vClusterClient = cluster.CurrentKubeClientFrom(ctx)
				Expect(vClusterClient).NotTo(BeNil())
				hostConfig = cluster.From(ctx, constants.GetHostClusterName()).KubernetesRestConfig()
				Expect(hostConfig).NotTo(BeNil())
				vClusterName = cluster.CurrentClusterNameFrom(ctx)
			})

			// createTestNamespace creates a namespace with the standard test label and registers cleanup.
			createTestNamespace := func(ctx context.Context, nsName string) {
				GinkgoHelper()
				_, err := vClusterClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{
						Name:   nsName,
						Labels: map[string]string{initialNsLabelKey: initialNsLabelValue},
					},
				}, metav1.CreateOptions{})
				Expect(err).To(Succeed())
				DeferCleanup(func(ctx context.Context) {
					err := vClusterClient.CoreV1().Namespaces().Delete(ctx, nsName, metav1.DeleteOptions{})
					if !kerrors.IsNotFound(err) {
						Expect(err).To(Succeed())
					}
				})
			}

			// waitPodRunning waits for a pod to reach Running phase.
			waitPodRunning := func(ctx context.Context, podName, ns string) {
				GinkgoHelper()
				Eventually(func(g Gomega) {
					pod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					g.Expect(err).NotTo(HaveOccurred(), "failed to get pod %s/%s", ns, podName)
					g.Expect(pod.Status.Phase).To(Equal(corev1.PodRunning),
						"pod %s/%s phase is %s, not yet Running", ns, podName, pod.Status.Phase)
				}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
			}

			defaultSecurityContext := func() *corev1.SecurityContext {
				return &corev1.SecurityContext{
					Capabilities: &corev1.Capabilities{
						Drop: []corev1.Capability{"ALL"},
					},
					RunAsNonRoot:             boolPtr(true),
					RunAsUser:                int64Ptr(12345),
					AllowPrivilegeEscalation: boolPtr(false),
					SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				}
			}

			It("should start a pod and sync status back to vCluster", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-status-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "test-" + suffix
				By("Creating a pod in the vCluster", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("Waiting for the pod to be running", func() {
					waitPodRunning(ctx, podName, ns)
				})

				By("Verifying pod status matches between vCluster and host", func() {
					vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
					hostNS := vClusterHostNamespace(vClusterName)
					pod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())

					// Since k8s 1.32, status.QOSClass field has become immutable,
					// hence we have stopped syncing it.
					pod.Status.QOSClass = vpod.Status.QOSClass
					Expect(vpod.Status).To(Equal(pod.Status))
				})

				By("Verifying ephemeral containers work (k8s > 1.22)", func() {
					version, err := vClusterClient.Discovery().ServerVersion()
					Expect(err).To(Succeed())
					if version != nil {
						minor, err := strconv.Atoi(strings.ReplaceAll(version.Minor, "+", ""))
						Expect(err).To(Succeed())
						if minor > 22 {
							vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
							Expect(err).To(Succeed())
							vpod.Spec.EphemeralContainers = []corev1.EphemeralContainer{{
								EphemeralContainerCommon: corev1.EphemeralContainerCommon{
									Name:  "busybox",
									Image: "busybox:1.28",
								},
							}}
							_, err = vClusterClient.CoreV1().Pods(ns).UpdateEphemeralContainers(ctx, vpod.Name, vpod, metav1.UpdateOptions{})
							Expect(err).To(Succeed())
							waitPodRunning(ctx, vpod.Name, vpod.Namespace)

							Eventually(func(g Gomega) {
								p, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, vpod.Name, metav1.GetOptions{})
								g.Expect(err).To(Succeed())
								g.Expect(p.Status.EphemeralContainerStatuses).NotTo(BeEmpty(),
									"expected ephemeral container statuses to be present")
							}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
						}
					}
				})
			})

			It("should schedule a pod without explicit scheduler using default-scheduler", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-sched-impl-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "implicit-sched-" + suffix
				By("Creating a pod without explicit schedulerName", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				By("Checking the scheduled event reports default-scheduler", func() {
					events, err := vClusterClient.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
						FieldSelector: "reason==Scheduled,involvedObject.name==" + podName,
					})
					Expect(err).To(Succeed())
					Expect(events.Items).To(HaveLen(1))
					Expect(events.Items[0].ReportingController).To(Equal("default-scheduler"))
				})
			})

			It("should schedule a pod with explicit default-scheduler using default-scheduler", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-sched-expl-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "explicit-sched-" + suffix
				By("Creating a pod with schedulerName=default-scheduler", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							SchedulerName: "default-scheduler",
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				By("Checking the scheduled event reports default-scheduler", func() {
					events, err := vClusterClient.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
						FieldSelector: "reason==Scheduled,involvedObject.name==" + podName,
					})
					Expect(err).To(Succeed())
					Expect(events.Items).To(HaveLen(1))
					Expect(events.Items[0].ReportingController).To(Equal("default-scheduler"))
				})
			})

			It("should sync readiness conditions back to the vCluster pod", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-readiness-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "readiness-" + suffix
				By("Creating a pod with a readiness gate", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							ReadinessGates: []corev1.PodReadinessGate{
								{ConditionType: "www.example.com/gate-1"},
							},
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				By("Verifying status matches between vCluster and host", func() {
					vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
					hostNS := vClusterHostNamespace(vClusterName)
					pod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					pod.Status.QOSClass = vpod.Status.QOSClass
					Expect(vpod.Status).To(Equal(pod.Status))
				})

				By("Updating readiness conditions and verifying they sync to host", func() {
					vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					vpod.Status.Conditions = append(vpod.Status.Conditions, corev1.PodCondition{
						Status: corev1.ConditionFalse,
						Type:   "www.example.com/gate-1",
					})
					_, err = vClusterClient.CoreV1().Pods(ns).UpdateStatus(ctx, vpod, metav1.UpdateOptions{})
					Expect(err).To(Succeed())

					waitPodRunning(ctx, podName, ns)

					pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
					hostNS := vClusterHostNamespace(vClusterName)
					Eventually(func(g Gomega) {
						pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(pPod.Status.Phase).To(Equal(corev1.PodRunning),
							"host pod not running, phase: %s", pPod.Status.Phase)
						g.Expect(len(pPod.Status.Conditions)).To(BeNumerically(">=", 5),
							"expected >= 5 conditions on host pod (4 standard + custom gate), got %d: %v",
							len(pPod.Status.Conditions), pPod.Status.Conditions)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})

			It("should start a pod with a non-default service account", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-sa-test-" + suffix
				createTestNamespace(ctx, ns)

				saName := "test-account-" + suffix
				podName := "pod-sa-" + suffix

				By("Creating a service account", func() {
					_, err := vClusterClient.CoreV1().ServiceAccounts(ns).Create(ctx, &corev1.ServiceAccount{
						ObjectMeta: metav1.ObjectMeta{Name: saName},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("Waiting for the service account to be available", func() {
					Eventually(func(g Gomega) {
						_, err := vClusterClient.CoreV1().ServiceAccounts(ns).Get(ctx, saName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				By("Creating a pod using the non-default service account", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							ServiceAccountName: saName,
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				By("Verifying the service account name is preserved", func() {
					vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					Expect(vpod.Spec.ServiceAccountName).To(Equal(saName))
				})
			})

			It("should expose ConfigMap data as env vars and volume files in a pod", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-cm-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "pod-cm-" + suffix
				cmName := "test-configmap-" + suffix
				cmKey := "test-key"
				cmKeyValue := "test-value"
				envVarName := "TEST_ENVVAR"
				fileName := "test.file"
				filePath := "/test-path"

				By("Creating a ConfigMap", func() {
					_, err := vClusterClient.CoreV1().ConfigMaps(ns).Create(ctx, &corev1.ConfigMap{
						ObjectMeta: metav1.ObjectMeta{Name: cmName},
						Data:       map[string]string{cmKey: cmKeyValue},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("Creating a pod that references the ConfigMap", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
									Env: []corev1.EnvVar{
										{
											Name: envVarName,
											ValueFrom: &corev1.EnvVarSource{
												ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
													LocalObjectReference: corev1.LocalObjectReference{Name: cmName},
													Key:                  cmKey,
												},
											},
										},
									},
									VolumeMounts: []corev1.VolumeMount{
										{Name: "volume-name", MountPath: filePath, ReadOnly: true},
									},
								},
							},
							Volumes: []corev1.Volume{
								{
									Name: "volume-name",
									VolumeSource: corev1.VolumeSource{
										ConfigMap: &corev1.ConfigMapVolumeSource{
											LocalObjectReference: corev1.LocalObjectReference{Name: cmName},
											Items:                []corev1.KeyToPath{{Key: cmKey, Path: fileName}},
										},
									},
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				hostNS := vClusterHostNamespace(vClusterName)

				By("Checking the env var value", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, pPodName, testingContainerName, []string{"sh", "-c", "echo $" + envVarName}, nil)
					Expect(err).To(Succeed())
					Expect(string(stdout)).To(Equal(cmKeyValue + "\n"))
					Expect(string(stderr)).To(BeEmpty())
				})

				By("Checking the mounted file content", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, pPodName, testingContainerName, []string{"cat", filePath + "/" + fileName}, nil)
					Expect(err).To(Succeed())
					Expect(string(stdout)).To(Equal(cmKeyValue))
					Expect(string(stderr)).To(BeEmpty())
				})
			})

			It("should expose Secret data as env vars and volume files in a pod", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-secret-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "pod-secret-" + suffix
				secretName := "test-secret-" + suffix
				secretKey := "test-key"
				secretKeyValue := "test-value"
				envVarName := "TEST_ENVVAR"
				fileName := "test.file"
				filePath := "/test-path"

				By("Creating a Secret", func() {
					_, err := vClusterClient.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
						ObjectMeta: metav1.ObjectMeta{Name: secretName},
						Data:       map[string][]byte{secretKey: []byte(secretKeyValue)},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				By("Creating a pod that references the Secret", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
									Env: []corev1.EnvVar{
										{
											Name: envVarName,
											ValueFrom: &corev1.EnvVarSource{
												SecretKeyRef: &corev1.SecretKeySelector{
													LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
													Key:                  secretKey,
												},
											},
										},
									},
									VolumeMounts: []corev1.VolumeMount{
										{Name: "volume-name", MountPath: filePath, ReadOnly: true},
									},
								},
							},
							Volumes: []corev1.Volume{
								{
									Name: "volume-name",
									VolumeSource: corev1.VolumeSource{
										Secret: &corev1.SecretVolumeSource{
											SecretName: secretName,
											Items:      []corev1.KeyToPath{{Key: secretKey, Path: fileName}},
										},
									},
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				hostNS := vClusterHostNamespace(vClusterName)

				By("Checking the env var value", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, pPodName, testingContainerName, []string{"sh", "-c", "echo $" + envVarName}, nil)
					Expect(err).To(Succeed())
					Expect(string(stdout)).To(Equal(secretKeyValue + "\n"))
					Expect(string(stderr)).To(BeEmpty())
				})

				By("Checking the mounted file content", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, pPodName, testingContainerName, []string{"cat", filePath + "/" + fileName}, nil)
					Expect(err).To(Succeed())
					Expect(string(stdout)).To(Equal(secretKeyValue))
					Expect(string(stderr)).To(BeEmpty())
				})
			})

			It("should not let a tenant Secret or ConfigMap labelled like a Helm release reach the host as a release record", func(ctx context.Context) {
				// GHSA-3j6c-xf77-p979: Helm on the host reads Secrets (or ConfigMaps with HELM_DRIVER=configmap)
				// labelled owner=helm,name=<release> in the vCluster namespace as revisions of that release, so the
				// owner label must never reach the host copy.
				suffix := random.String(6)
				ns := "pod-helm-labels-test-" + suffix
				createTestNamespace(ctx, ns)

				// the release the tenant targets is the vCluster's own Helm release in its host namespace
				release := vClusterName
				helmLabels := map[string]string{translate.HelmOwnerLabel: "helm", "name": release}
				labelledAtCreate := "helm-labelled-at-create-" + suffix
				labelledLater := "helm-labelled-later-" + suffix
				podName := "pod-helm-labels-" + suffix
				hostNS := vClusterHostNamespace(vClusterName)
				// the start of a gzipped, base64 encoded release, which is all a record needs for this test
				const releasePayload = "H4sI"

				By("Creating a helm.sh/release.v1 Secret and a ConfigMap with the Helm labels, and one of each without", func() {
					for name, objLabels := range map[string]map[string]string{labelledAtCreate: helmLabels, labelledLater: nil} {
						Eventually(func(g Gomega) {
							_, err := vClusterClient.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
								ObjectMeta: metav1.ObjectMeta{Name: name, Labels: objLabels},
								Type:       "helm.sh/release.v1",
								Data:       map[string][]byte{"release": []byte(releasePayload)},
							}, metav1.CreateOptions{})
							if !kerrors.IsAlreadyExists(err) {
								g.Expect(err).To(Succeed())
							}
							_, err = vClusterClient.CoreV1().ConfigMaps(ns).Create(ctx, &corev1.ConfigMap{
								ObjectMeta: metav1.ObjectMeta{Name: name, Labels: objLabels},
								Data:       map[string]string{"release": releasePayload},
							}, metav1.CreateOptions{})
							if !kerrors.IsAlreadyExists(err) {
								g.Expect(err).To(Succeed())
							}
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
					}
				})

				By("Creating a pod that references all of them, so they are synced to the host", func() {
					volumes := []corev1.Volume{}
					mounts := []corev1.VolumeMount{}
					for _, name := range []string{labelledAtCreate, labelledLater} {
						volumes = append(volumes,
							corev1.Volume{Name: "secret-" + name, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name}}},
							corev1.Volume{Name: "cm-" + name, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}},
						)
						mounts = append(mounts,
							corev1.VolumeMount{Name: "secret-" + name, MountPath: "/secret-" + name, ReadOnly: true},
							corev1.VolumeMount{Name: "cm-" + name, MountPath: "/cm-" + name, ReadOnly: true},
						)
					}
					// retried, because the namespace's default service account may not exist yet
					Eventually(func(g Gomega) {
						_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
							ObjectMeta: metav1.ObjectMeta{Name: podName},
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
									VolumeMounts:    mounts,
								}},
								Volumes: volumes,
							},
						}, metav1.CreateOptions{})
						if kerrors.IsAlreadyExists(err) {
							return
						}
						g.Expect(err).To(Succeed())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				pLabelledAtCreate := translate.SingleNamespaceHostName(labelledAtCreate, ns, vClusterName)
				pLabelledLater := translate.SingleNamespaceHostName(labelledLater, ns, vClusterName)
				for _, kind := range []string{"Secret", "ConfigMap"} {
					expectHelmLabelsKeptOffHostObject(ctx, hostClient, kind, hostNS, pLabelledAtCreate, release)

					By("Waiting for the unlabelled "+kind+" to be synced to the host", func() {
						Eventually(func(g Gomega) {
							_, err := hostObjectLabels(ctx, hostClient, kind, hostNS, pLabelledLater)
							g.Expect(err).To(Succeed())
						}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
					})
				}

				By("Adding the Helm labels to the synced Secret and ConfigMap", func() {
					Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
						secret, err := vClusterClient.CoreV1().Secrets(ns).Get(ctx, labelledLater, metav1.GetOptions{})
						if err != nil {
							return err
						}
						secret.Labels = helmLabels
						_, err = vClusterClient.CoreV1().Secrets(ns).Update(ctx, secret, metav1.UpdateOptions{})
						return err
					})).To(Succeed())
					Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
						configMap, err := vClusterClient.CoreV1().ConfigMaps(ns).Get(ctx, labelledLater, metav1.GetOptions{})
						if err != nil {
							return err
						}
						configMap.Labels = helmLabels
						_, err = vClusterClient.CoreV1().ConfigMaps(ns).Update(ctx, configMap, metav1.UpdateOptions{})
						return err
					})).To(Succeed())
				})

				for _, kind := range []string{"Secret", "ConfigMap"} {
					expectHelmLabelsKeptOffHostObject(ctx, hostClient, kind, hostNS, pLabelledLater, release)
				}
			})

			It("should resolve dependent environment variables correctly", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-depenv-test-" + suffix
				createTestNamespace(ctx, ns)

				svcName := "myservice"
				svcPort := 80
				myProtocol := "https"
				podName := "pod-depenv-" + suffix

				By("Creating a service for environment variable injection", func() {
					_, err := vClusterClient.CoreV1().Services(ns).Create(ctx, &corev1.Service{
						ObjectMeta: metav1.ObjectMeta{Name: svcName},
						Spec: corev1.ServiceSpec{
							Selector: map[string]string{"doesnt": "matter"},
							Ports:    []corev1.ServicePort{{Port: int32(svcPort)}},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				// Wait for the service to be synced to the host with a ClusterIP assigned
				hostNSForSvc := vClusterHostNamespace(vClusterName)
				Eventually(func(g Gomega) {
					pSvcName := translate.SingleNamespaceHostName(svcName, ns, vClusterName)
					pSvc, err := hostClient.CoreV1().Services(hostNSForSvc).Get(ctx, pSvcName, metav1.GetOptions{})
					g.Expect(err).NotTo(HaveOccurred(), "host service not yet synced")
					g.Expect(pSvc.Spec.ClusterIP).NotTo(BeEmpty(), "host service ClusterIP not yet assigned")
				}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())

				By("Creating a pod with dependent env vars", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
									Env: []corev1.EnvVar{
										{Name: "FIRST", Value: "Hello"},
										{Name: "SECOND", Value: "World"},
										{Name: "HELLO_WORLD", Value: "$(FIRST) $(SECOND)"},
										{Name: "ESCAPED_VAR", Value: "$$(FIRST)"},
										{Name: "MY_PROTOCOL", Value: myProtocol},
										{Name: "MY_SERVICE", Value: "$(MY_PROTOCOL)://$(" + strings.ToUpper(svcName) + "_SERVICE_HOST):$(" + strings.ToUpper(svcName) + "_SERVICE_PORT)"},
									},
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				hostNS := vClusterHostNamespace(vClusterName)

				By("Checking dependent env var resolution", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, pPodName, testingContainerName, []string{"sh", "-c", "echo $HELLO_WORLD"}, nil)
					Expect(err).To(Succeed())
					Expect(string(stdout)).To(Equal("Hello World\n"))
					Expect(string(stderr)).To(BeEmpty())
				})

				By("Checking escaped var resolution", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, pPodName, testingContainerName, []string{"sh", "-c", "echo $ESCAPED_VAR"}, nil)
					Expect(err).To(Succeed())
					Expect(string(stdout)).To(Equal("$(FIRST)\n"))
					Expect(string(stderr)).To(BeEmpty())
				})

				By("Checking service env var resolution", func() {
					stdout, stderr, err := podhelper.ExecBuffered(ctx, hostConfig, hostNS, pPodName, testingContainerName, []string{"sh", "-c", "echo $MY_SERVICE"}, nil)
					Expect(err).To(Succeed())
					Expect(string(stdout)).To(MatchRegexp(fmt.Sprintf("^%s://%s:%d\n$", myProtocol, ipRegExp, svcPort)))
					Expect(string(stderr)).To(BeEmpty())
				})
			})

			It("should propagate namespace labels to host pod labels", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-nslabel-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "pod-nslabel-" + suffix
				By("Creating a pod", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				hostNS := vClusterHostNamespace(vClusterName)

				// findNsLabel scans pod labels for a namespace-prefixed label matching the
				// expected value. translate.HostLabelNamespace uses a process-global VClusterName
				// which is not set in the test process, so we search by value+prefix instead.
				nsLabelPrefix := "vcluster.loft.sh/ns-label-"
				findNsLabel := func(podLabels map[string]string, expectedValue string) string {
					for k, v := range podLabels {
						if strings.HasPrefix(k, nsLabelPrefix) && v == expectedValue {
							return k
						}
					}
					return ""
				}

				By("Checking the initial namespace label is present on the host pod", func() {
					pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					pKey := findNsLabel(pPod.GetLabels(), initialNsLabelValue)
					Expect(pKey).NotTo(BeEmpty(),
						"no namespace label with value %q found on host pod, labels: %v",
						initialNsLabelValue, pPod.GetLabels())
				})

				additionalLabelKey := "another-one"
				additionalLabelValue := "good-syncer"

				By("Adding a label to the namespace and verifying it propagates", func() {
					err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
						namespace, err := vClusterClient.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
						if err != nil {
							return err
						}
						labels := namespace.GetLabels()
						labels[additionalLabelKey] = additionalLabelValue
						namespace.SetLabels(labels)
						_, err = vClusterClient.CoreV1().Namespaces().Update(ctx, namespace, metav1.UpdateOptions{})
						return err
					})
					Expect(err).To(Succeed())

					Eventually(func(g Gomega) {
						pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						pKey := findNsLabel(pPod.GetLabels(), additionalLabelValue)
						g.Expect(pKey).NotTo(BeEmpty(),
							"namespace label with value %q not yet propagated to host pod, labels: %v",
							additionalLabelValue, pPod.GetLabels())
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})
			})

			It("should sync service account tokens through secrets", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-satoken-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "pod-satoken-" + suffix
				By("Creating a pod", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: ns},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{Name: podName, Image: "nginx"},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				hostNS := vClusterHostNamespace(vClusterName)

				By("Verifying the service account token annotation is not present on host pod", func() {
					pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					_, ok := pPod.GetAnnotations()[podtranslate.PodServiceAccountTokenSecretName]
					Expect(ok).To(BeFalse(), "service account token annotation should not be present")
				})

				By("Verifying the SA token secret exists in host cluster", func() {
					secretName := translate.SingleNamespaceHostName(fmt.Sprintf("%s-sa-token", podName), ns, vClusterName)
					_, err := hostClient.CoreV1().Secrets(hostNS).Get(ctx, secretName, metav1.GetOptions{})
					Expect(err).To(Succeed())
				})

				By("Verifying the token of the injected kube-api-access volume lives one day", func() {
					vPod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					volumeName, requested := projectedTokenLifetime(vPod)
					Expect(volumeName).NotTo(BeEmpty(), "pod %s/%s has no service account token projection", ns, podName)
					Expect(requested).To(Equal(3607*time.Second), "volume %s is not the kube-api-access volume that the API server injects", volumeName)

					secretName := translate.SingleNamespaceHostName(fmt.Sprintf("%s-sa-token", podName), ns, vClusterName)
					secret, err := hostClient.CoreV1().Secrets(hostNS).Get(ctx, secretName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					Expect(tokenLifetime(string(secret.Data[volumeName]))).To(Equal(24*time.Hour),
						"the token in secret %s/%s must live one day", hostNS, secretName)
				})

				By("Verifying projected volume uses a secret instead of direct SA token", func() {
					pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					secretName := translate.SingleNamespaceHostName(fmt.Sprintf("%s-sa-token", podName), ns, vClusterName)
					for _, volume := range pPod.Spec.Volumes {
						if volume.Projected != nil {
							for _, source := range volume.Projected.Sources {
								if source.Secret != nil {
									Expect(source.Secret.Name).To(Equal(secretName))
								}
							}
						}
					}
				})
			})

			It("should perform bidirectional sync on labels and annotations", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-bidir-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "pod-bidir-" + suffix
				hostNS := vClusterHostNamespace(vClusterName)

				By("Creating a pod with initial annotations and labels", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name: podName,
							Annotations: map[string]string{
								"vcluster-annotation": "from vCluster with love",
							},
							Labels: map[string]string{
								"vcluster-specific-label": "with_its_value",
							},
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				additionalLabelKey := "another-one"
				additionalLabelValue := "good-syncer"
				additionalAnnotationKey := "annotation-key"
				additionalAnnotationValue := "annotation-value"

				By("Adding labels and annotations on the host pod", func() {
					err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
						pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						if pPod.Labels == nil {
							pPod.Labels = map[string]string{}
						}
						pPod.Labels[additionalLabelKey] = additionalLabelValue
						if pPod.Annotations == nil {
							pPod.Annotations = map[string]string{}
						}
						pPod.Annotations[additionalAnnotationKey] = additionalAnnotationValue
						_, err = hostClient.CoreV1().Pods(hostNS).Update(ctx, pPod, metav1.UpdateOptions{})
						return err
					})
					Expect(err).To(Succeed())
				})

				By("Verifying host-added labels and annotations sync to vCluster", func() {
					Eventually(func(g Gomega) {
						vPod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(vPod.Annotations).To(HaveKeyWithValue(additionalAnnotationKey, additionalAnnotationValue),
							"annotation not synced from host to vCluster")
						g.Expect(vPod.Labels).To(HaveKeyWithValue(additionalLabelKey, additionalLabelValue),
							"label not synced from host to vCluster")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				additionalLabelValueFromVCluster := "good-syncer-from-vcluster"
				additionalAnnotationValueFromVCluster := "annotation-value-from-vcluster"

				By("Updating labels and annotations from vCluster side", func() {
					err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
						vPod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						if vPod.Labels == nil {
							vPod.Labels = map[string]string{}
						}
						vPod.Labels[additionalLabelKey] = additionalLabelValueFromVCluster
						if vPod.Annotations == nil {
							vPod.Annotations = map[string]string{}
						}
						vPod.Annotations[additionalAnnotationKey] = additionalAnnotationValueFromVCluster
						_, err = vClusterClient.CoreV1().Pods(ns).Update(ctx, vPod, metav1.UpdateOptions{})
						return err
					})
					Expect(err).To(Succeed())
				})

				By("Verifying vCluster-updated values sync to host", func() {
					Eventually(func(g Gomega) {
						pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(pPod.Annotations).To(HaveKeyWithValue(additionalAnnotationKey, additionalAnnotationValueFromVCluster),
							"annotation not synced from vCluster to host")
						g.Expect(pPod.Labels).To(HaveKeyWithValue(additionalLabelKey, additionalLabelValueFromVCluster),
							"label not synced from vCluster to host")
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})
			})

			It("should increment pod generation when tolerations are updated", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-gen-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "pod-gen-" + suffix
				By("Creating a pod", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:            testingContainerName,
									Image:           testingContainerImage,
									ImagePullPolicy: corev1.PullIfNotPresent,
									SecurityContext: defaultSecurityContext(),
								},
							},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				waitPodRunning(ctx, podName, ns)

				By("Waiting for status.observedGeneration to reach 1", func() {
					Eventually(func(g Gomega) {
						vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(vpod.Status.ObservedGeneration).To(BeNumerically("==", 1),
							"status.observedGeneration is %d, expected 1", vpod.Status.ObservedGeneration)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				By("Updating pod tolerations to trigger a generation bump", func() {
					err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
						vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						if err != nil {
							return err
						}
						vpod.Spec.Tolerations = append(vpod.Spec.Tolerations, corev1.Toleration{
							Key:      "e2e-generation-test",
							Operator: corev1.TolerationOpExists,
							Effect:   corev1.TaintEffectNoExecute,
						})
						_, err = vClusterClient.CoreV1().Pods(ns).Update(ctx, vpod, metav1.UpdateOptions{})
						return err
					})
					Expect(err).To(Succeed())
				})

				By("Waiting for status.observedGeneration to reach 2", func() {
					Eventually(func(g Gomega) {
						vpod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						g.Expect(err).To(Succeed())
						g.Expect(vpod.Status.ObservedGeneration).To(BeNumerically(">=", 2),
							"status.observedGeneration is %d, expected >= 2", vpod.Status.ObservedGeneration)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})
			})

			It("should preserve virtual pod QOS class", func(ctx context.Context) {
				// Regression test for https://github.com/loft-sh/vcluster/issues/3578: the syncer
				// copied the QOS class between pods, which K8s 1.32+ rejects because the field
				// cannot change. Setting spec.subdomain gives the host pod a different QOS class
				// than the virtual pod; the bug only shows when the two differ.
				suffix := random.String(6)
				ns := "pod-qos-test-" + suffix
				createTestNamespace(ctx, ns)

				podName := "qos-" + suffix
				By("Creating a pod without resource requests and with a subdomain", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName},
						Spec: corev1.PodSpec{
							Subdomain: "pod-qos",
							Containers: []corev1.Container{{
								Name:            testingContainerName,
								Image:           testingContainerImage,
								ImagePullPolicy: corev1.PullIfNotPresent,
								SecurityContext: defaultSecurityContext(),
							}},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				hostNS := vClusterHostNamespace(vClusterName)
				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				By("Waiting for the QOS classes to diverge: virtual BestEffort, host Burstable", func() {
					Eventually(func(g Gomega) {
						pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "failed to get host pod %s/%s", hostNS, pPodName)
						g.Expect(pPod.Status.QOSClass).To(Equal(corev1.PodQOSBurstable),
							"host pod QOS class is %s, expected the injected rewrite-hosts init container to make it Burstable", pPod.Status.QOSClass)

						vPod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "failed to get pod %s/%s", ns, podName)
						g.Expect(vPod.Status.QOSClass).To(Equal(corev1.PodQOSBestEffort),
							"virtual pod QOS class is %s, expected BestEffort", vPod.Status.QOSClass)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				readyCondition := And(
					HaveField("Type", corev1.PodReady),
					HaveField("Status", corev1.ConditionTrue),
				)

				By("Waiting for the pod to be Running with Ready=True despite the divergence", func() {
					waitPodRunning(ctx, podName, ns)
					Eventually(func(g Gomega) {
						pod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "failed to get pod %s/%s", ns, podName)
						g.Expect(pod.Status.Conditions).To(ContainElement(readyCondition),
							"pod Ready condition is not yet True: %v", pod.Status.Conditions)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("Verifying both sides keep their own QOS class, the pod stays Ready, and no immutable-field sync errors occur", func() {
					Consistently(func(g Gomega) {
						vPod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "failed to get pod %s/%s", ns, podName)
						g.Expect(vPod.Status.QOSClass).To(Equal(corev1.PodQOSBestEffort),
							"virtual pod QOS class was overwritten to %s", vPod.Status.QOSClass)
						g.Expect(vPod.Status.Conditions).To(ContainElement(readyCondition),
							"pod Ready condition flapped away from True: %v", vPod.Status.Conditions)

						pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
						g.Expect(err).To(Succeed(), "failed to get host pod %s/%s", hostNS, pPodName)
						g.Expect(pPod.Status.QOSClass).To(Equal(corev1.PodQOSBurstable),
							"host pod QOS class was overwritten to %s", pPod.Status.QOSClass)

						// Guards against the syncer's QOS preservation being removed: the
						// apiserver rejects the write, so the stored values above stay correct
						// either way and only the sync error event reveals it.
						events, err := vClusterClient.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
							FieldSelector: "involvedObject.name=" + podName,
						})
						g.Expect(err).To(Succeed(), "failed to list events for pod %s/%s", ns, podName)
						for _, event := range events.Items {
							if event.Reason != "SyncError" {
								continue
							}
							g.Expect(event.Message).NotTo(ContainSubstring("qosClass"),
								"the syncer tried to overwrite the immutable QOS class: %s", event.Message)
						}
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
				})
			})
		},
	)
}

func boolPtr(b bool) *bool    { return &b }
func int64Ptr(i int64) *int64 { return &i }

// expectHelmLabelsKeptOffHostObject waits until the host Secret or ConfigMap carries the tenant's name label, which
// shows the tenant's labels were synced, and asserts that it keeps not carrying the owner label, without which Helm on
// the host does not select it as a record of the release.
func expectHelmLabelsKeptOffHostObject(ctx context.Context, hostClient kubernetes.Interface, kind, hostNS, hostName, release string) {
	GinkgoHelper()
	By(fmt.Sprintf("Waiting for host %s %s to carry the tenant's labels without the Helm owner label", kind, hostName), func() {
		Eventually(func(g Gomega) {
			objLabels, err := hostObjectLabels(ctx, hostClient, kind, hostNS, hostName)
			g.Expect(err).To(Succeed())
			if _, ok := objLabels[translate.HelmOwnerLabel]; ok {
				StopTrying(fmt.Sprintf("host %s %s carries the Helm owner label: %v", kind, hostName, objLabels)).Now()
			}
			g.Expect(objLabels).To(HaveKeyWithValue("name", release))
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
	})

	// Eventually stops at the first clean poll, so a later sync that adds the label back would go unseen
	By(fmt.Sprintf("Checking that host %s %s keeps the Helm owner label off", kind, hostName), func() {
		Consistently(func(g Gomega) {
			objLabels, err := hostObjectLabels(ctx, hostClient, kind, hostNS, hostName)
			g.Expect(err).To(Succeed())
			g.Expect(objLabels).NotTo(HaveKey(translate.HelmOwnerLabel), "host %s %s carries the Helm owner label: %v", kind, hostName, objLabels)
		}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutShort).Should(Succeed())
	})
}

// hostObjectLabels returns the labels of a host Secret or ConfigMap
func hostObjectLabels(ctx context.Context, hostClient kubernetes.Interface, kind, hostNS, hostName string) (map[string]string, error) {
	switch kind {
	case "Secret":
		obj, err := hostClient.CoreV1().Secrets(hostNS).Get(ctx, hostName, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return obj.Labels, nil
	case "ConfigMap":
		obj, err := hostClient.CoreV1().ConfigMaps(hostNS).Get(ctx, hostName, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return obj.Labels, nil
	}
	return nil, fmt.Errorf("unsupported kind %s", kind)
}

// vClusterHostNamespace returns the Control Plane Cluster namespace that
// vcluster uses for a Tenant Cluster with the given name.
func vClusterHostNamespace(vClusterName string) string { return "vcluster-" + vClusterName }

// refreshTokenSeconds is the token lifetime of the refresh specs. It is the
// smallest lifetime that the API server accepts. The syncer replaces such a
// token four minutes before it expires.
const refreshTokenSeconds = 600

const (
	// tokenReaderVolume is the projected volume of the token reader pod.
	tokenReaderVolume = "refresh-token"

	// tokenReaderMountPath is the directory of tokenReaderVolume in the
	// container of the token reader pod.
	tokenReaderMountPath = "/var/run/refresh"
)

// PodTokenRefreshSpec registers the specs. useSecrets must be the value of
// sync.toHost.pods.useSecretsForSATokens in the vCluster config. The last
// spec scales the control plane down and up again. After it, the suite
// connection to the vCluster does not work. Thus register PodTokenRefreshSpec
// after all other specs of its vCluster.
func PodTokenRefreshSpec(useSecrets bool) {
	holder := "host pod annotations"
	if useSecrets {
		holder = "secrets"
	}

	Describe("Service account token refresh in "+holder,
		labels.Core, labels.Pods, labels.Sync,
		func() {
			var (
				hostClient     kubernetes.Interface
				vClusterClient kubernetes.Interface
				vClusterName   string
			)

			BeforeEach(func(ctx context.Context) {
				hostClient = cluster.KubeClientFrom(ctx, constants.GetHostClusterName())
				Expect(hostClient).NotTo(BeNil())
				vClusterClient = cluster.CurrentKubeClientFrom(ctx)
				Expect(vClusterClient).NotTo(BeNil())
				vClusterName = cluster.CurrentClusterNameFrom(ctx)
			})

			// createTokenReader creates the namespace ns and a pod that prints
			// the hash of its token file every five seconds. It waits until the
			// pod runs.
			createTokenReader := func(ctx context.Context, ns, podName string) {
				GinkgoHelper()
				_, err := vClusterClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{Name: ns},
				}, metav1.CreateOptions{})
				Expect(err).To(Succeed())
				DeferCleanup(func(ctx context.Context) {
					// A spec can connect to the vCluster again, thus use the
					// client that vClusterClient has at cleanup time.
					err := vClusterClient.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{})
					if !kerrors.IsNotFound(err) {
						Expect(err).To(Succeed())
					}
				})

				By("Creating a pod that prints the hash of its token file", func() {
					_, err := vClusterClient.CoreV1().Pods(ns).Create(ctx, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: podName, Namespace: ns},
						Spec: corev1.PodSpec{
							AutomountServiceAccountToken: boolPtr(false),
							Containers: []corev1.Container{{
								Name:         "token-reader",
								Image:        "busybox:1.28",
								Command:      []string{"sh", "-c", "while true; do sha256sum " + tokenReaderMountPath + "/token; sleep 5; done"},
								VolumeMounts: []corev1.VolumeMount{{Name: tokenReaderVolume, MountPath: tokenReaderMountPath, ReadOnly: true}},
							}},
							Volumes: []corev1.Volume{{
								Name: tokenReaderVolume,
								VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
									Sources: []corev1.VolumeProjection{{
										ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: int64Ptr(refreshTokenSeconds)},
									}},
								}},
							}},
						},
					}, metav1.CreateOptions{})
					Expect(err).To(Succeed())
				})

				Eventually(func(g Gomega) {
					pod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					g.Expect(err).To(Succeed())
					g.Expect(pod.Status.Phase).To(Equal(corev1.PodRunning), "pod %s/%s phase is %s", ns, podName, pod.Status.Phase)
				}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
			}

			// hostToken returns the token that the host cluster keeps for the
			// volume of the token reader pod, and the token hash that the
			// container printed last.
			hostToken := func(ctx context.Context, g Gomega, ns, podName string) (string, string) {
				hostNS := vClusterHostNamespace(vClusterName)
				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				var token string
				if useSecrets {
					secretName := translate.SingleNamespaceHostName(fmt.Sprintf("%s-sa-token", podName), ns, vClusterName)
					secret, err := hostClient.CoreV1().Secrets(hostNS).Get(ctx, secretName, metav1.GetOptions{})
					g.Expect(err).To(Succeed())
					token = string(secret.Data[tokenReaderVolume])
					g.Expect(token).NotTo(BeEmpty(), "secret %s/%s has no token for volume %s", hostNS, secretName, tokenReaderVolume)
				} else {
					pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					g.Expect(err).To(Succeed())
					annotation := tokenAnnotationOfVolume(pPod, tokenReaderVolume)
					g.Expect(annotation).NotTo(BeEmpty(), "host pod %s/%s does not read volume %s from a token annotation", hostNS, pPodName, tokenReaderVolume)
					token = pPod.Annotations[annotation]
				}

				logs, err := hostClient.CoreV1().Pods(hostNS).GetLogs(pPodName, &corev1.PodLogOptions{Container: "token-reader", TailLines: int64Ptr(1)}).DoRaw(ctx)
				g.Expect(err).To(Succeed())
				fields := strings.Fields(string(logs))
				g.Expect(fields).NotTo(BeEmpty(), "container printed no token hash yet")
				return token, fields[0]
			}

			// expectAuthenticated checks that the vCluster accepts token as a
			// token of the default service account in ns.
			expectAuthenticated := func(ctx context.Context, token, ns string) {
				GinkgoHelper()
				review, err := vClusterClient.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
					Spec: authenticationv1.TokenReviewSpec{Token: token},
				}, metav1.CreateOptions{})
				Expect(err).To(Succeed())
				Expect(review.Status.Authenticated).To(BeTrue(), "token review error: %s", review.Status.Error)
				Expect(review.Status.User.Username).To(Equal("system:serviceaccount:" + ns + ":default"))
			}

			It("should replace the token of a running pod before it expires", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-token-refresh-" + suffix
				podName := "token-reader-" + suffix
				createTokenReader(ctx, ns, podName)

				var (
					firstToken  string
					firstExpiry time.Time
				)
				By("Checking that the token has the lifetime of the projection", func() {
					Eventually(func(g Gomega) {
						token, fileHash := hostToken(ctx, g, ns, podName)
						issued, expiry, err := tokenTimes(token)
						g.Expect(err).To(Succeed())
						g.Expect(expiry.Sub(issued)).To(Equal(refreshTokenSeconds * time.Second))
						g.Expect(fileHash).To(Equal(tokenHash(token)), "the token file must contain the token of the "+holder)
						firstToken, firstExpiry = token, expiry
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeout).Should(Succeed())
				})

				var newToken string
				By("Waiting for the new token to reach the container before the first token expires", func() {
					Eventually(func(g Gomega) {
						token, fileHash := hostToken(ctx, g, ns, podName)
						// Compare hashes, thus a failure does not write tokens to the log.
						g.Expect(tokenHash(token)).NotTo(Equal(tokenHash(firstToken)), "the syncer did not replace the token yet")
						g.Expect(fileHash).To(Equal(tokenHash(token)), "the token file does not contain the new token yet")
						newToken = token
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(time.Until(firstExpiry)).Should(Succeed())
					Expect(time.Now()).To(BeTemporally("<", firstExpiry), "the container got the new token after the first token expired")
				})

				By("Checking that the new token authenticates against the vCluster", func() {
					Expect(tokenLifetime(newToken)).To(Equal(refreshTokenSeconds * time.Second))
					expectAuthenticated(ctx, newToken, ns)
				})
			})

			It("should replace the expired token of a pod that kept running while the control plane was scaled to zero", func(ctx context.Context) {
				suffix := random.String(6)
				ns := "pod-token-pause-" + suffix
				podName := "token-reader-" + suffix
				createTokenReader(ctx, ns, podName)

				hostNS := vClusterHostNamespace(vClusterName)
				pPodName := translate.SingleNamespaceHostName(podName, ns, vClusterName)
				hostKubeconfig := cluster.From(ctx, constants.GetHostClusterName()).GetKubeconfig()

				// startControlPlane scales the control plane to one replica and
				// connects to the vCluster again. The suite connection stops
				// with the control plane pod.
				scaledDown := false
				startControlPlane := func(ctx context.Context) {
					GinkgoHelper()
					Expect(scaleControlPlane(ctx, hostClient, hostNS, vClusterName, 1)).To(Succeed())
					waitForReadyControlPlane(ctx, hostClient, hostNS, vClusterName)
					vClusterClient = kubernetes.NewForConfigOrDie(reconnectVCluster(ctx, vClusterName, hostNS, hostKubeconfig))
					scaledDown = false
				}

				var hostPodUID, virtualPodUID types.UID
				By("Recording the UIDs of the virtual pod and of the host pod", func() {
					vPod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					virtualPodUID, hostPodUID = vPod.UID, pPod.UID
				})

				By("Scaling the control plane to zero", func() {
					Expect(scaleControlPlane(ctx, hostClient, hostNS, vClusterName, 0)).To(Succeed())
					scaledDown = true
					DeferCleanup(func(ctx context.Context) {
						// A failed step can leave the control plane at zero. The
						// cleanup of the namespace needs a running vCluster.
						if scaledDown {
							startControlPlane(ctx)
						}
					})
					Eventually(func(g Gomega) {
						pods, err := controlPlanePods(ctx, hostClient, hostNS, vClusterName)
						g.Expect(err).To(Succeed())
						g.Expect(pods).To(BeEmpty(), "control plane pods of %s still exist in %s", vClusterName, hostNS)
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
				})

				var (
					oldToken  string
					oldExpiry time.Time
				)
				By("Reading the token of the pod while the control plane is down", func() {
					Eventually(func(g Gomega) {
						token, fileHash := hostToken(ctx, g, ns, podName)
						g.Expect(fileHash).To(Equal(tokenHash(token)), "the token file must contain the token of the "+holder)
						_, expiry, err := tokenTimes(token)
						g.Expect(err).To(Succeed())
						oldToken, oldExpiry = token, expiry
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())
				})

				By("Waiting until the token of the pod expires", func() {
					Eventually(time.Now).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(time.Until(oldExpiry) + constants.PollingTimeout).
						Should(BeTemporally(">", oldExpiry))
				})

				By("Checking that the pod still runs with the expired token", func() {
					pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					Expect(pPod.UID).To(Equal(hostPodUID), "the host pod %s/%s was created again while the control plane was down", hostNS, pPodName)
					Expect(pPod.Status.Phase).To(Equal(corev1.PodRunning), "host pod %s/%s phase is %s", hostNS, pPodName, pPod.Status.Phase)
					token, fileHash := hostToken(ctx, Default, ns, podName)
					Expect(tokenHash(token)).To(Equal(tokenHash(oldToken)), "the token changed while the control plane was down")
					Expect(fileHash).To(Equal(tokenHash(oldToken)), "the token file does not contain the expired token")
				})

				By("Scaling the control plane up again", func() {
					startControlPlane(ctx)
				})

				var newToken string
				By("Waiting for the new token to reach the container", func() {
					Eventually(func(g Gomega) {
						token, fileHash := hostToken(ctx, g, ns, podName)
						// Compare hashes, thus a failure does not write tokens to the log.
						g.Expect(tokenHash(token)).NotTo(Equal(tokenHash(oldToken)), "the syncer did not replace the expired token yet")
						g.Expect(fileHash).To(Equal(tokenHash(token)), "the token file does not contain the new token yet")
						newToken = token
					}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
				})

				By("Checking that the virtual pod and the host pod are the same pods", func() {
					vPod, err := vClusterClient.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					Expect(vPod.UID).To(Equal(virtualPodUID), "the virtual pod %s/%s was created again", ns, podName)
					pPod, err := hostClient.CoreV1().Pods(hostNS).Get(ctx, pPodName, metav1.GetOptions{})
					Expect(err).To(Succeed())
					Expect(pPod.UID).To(Equal(hostPodUID), "the host pod %s/%s was created again", hostNS, pPodName)
				})

				By("Checking that the new token authenticates against the vCluster", func() {
					expectAuthenticated(ctx, newToken, ns)
				})
			})
		},
	)
}

// projectedTokenLifetime returns the name of the volume with the service
// account token projection of pod, and the lifetime that the projection
// requests.
func projectedTokenLifetime(pod *corev1.Pod) (string, time.Duration) {
	for _, volume := range pod.Spec.Volumes {
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if source.ServiceAccountToken != nil && source.ServiceAccountToken.ExpirationSeconds != nil {
				return volume.Name, time.Duration(*source.ServiceAccountToken.ExpirationSeconds) * time.Second
			}
		}
	}
	return "", 0
}

// tokenAnnotationOfVolume returns the host pod annotation from which the
// projected volume volumeName of pPod reads its token.
func tokenAnnotationOfVolume(pPod *corev1.Pod, volumeName string) string {
	for _, volume := range pPod.Spec.Volumes {
		if volume.Name != volumeName || volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if source.DownwardAPI == nil {
				continue
			}
			for _, item := range source.DownwardAPI.Items {
				if item.FieldRef != nil && strings.HasPrefix(item.FieldRef.FieldPath, "metadata.annotations['") {
					return strings.TrimSuffix(strings.TrimPrefix(item.FieldRef.FieldPath, "metadata.annotations['"), "']")
				}
			}
		}
	}
	return ""
}

// tokenLifetime returns the time between the iat and the exp claims of a JWT.
func tokenLifetime(token string) (time.Duration, error) {
	issued, expiry, err := tokenTimes(token)
	if err != nil {
		return 0, err
	}
	return expiry.Sub(issued), nil
}

// tokenTimes returns the iat and the exp claims of a JWT.
func tokenTimes(token string) (time.Time, time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, time.Time{}, fmt.Errorf("token has %d parts, want 3", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("decode token payload: %w", err)
	}
	claims := struct {
		IssuedAt int64 `json:"iat"`
		Expiry   int64 `json:"exp"`
	}{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse token payload: %w", err)
	}
	return time.Unix(claims.IssuedAt, 0), time.Unix(claims.Expiry, 0), nil
}

// tokenHash returns the hash that sha256sum prints for a file with token.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// scaleControlPlane sets the replicas of the control plane StatefulSet of the
// vCluster name through the scale subresource, as `kubectl scale` does.
func scaleControlPlane(ctx context.Context, hostClient kubernetes.Interface, namespace, name string, replicas int32) error {
	scale, err := hostClient.AppsV1().StatefulSets(namespace).GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	scale.Spec.Replicas = replicas
	_, err = hostClient.AppsV1().StatefulSets(namespace).UpdateScale(ctx, name, scale, metav1.UpdateOptions{})
	return err
}

// controlPlanePods returns the control plane pods of the vCluster name.
func controlPlanePods(ctx context.Context, hostClient kubernetes.Interface, namespace, name string) ([]corev1.Pod, error) {
	pods, err := hostClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app=vcluster,release=" + name,
	})
	if err != nil {
		return nil, err
	}
	return pods.Items, nil
}

// waitForReadyControlPlane waits until the vCluster name has one control
// plane pod and all its containers are ready.
func waitForReadyControlPlane(ctx context.Context, hostClient kubernetes.Interface, namespace, name string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		pods, err := controlPlanePods(ctx, hostClient, namespace, name)
		g.Expect(err).To(Succeed())
		g.Expect(pods).To(HaveLen(1), "want one control plane pod of %s in %s", name, namespace)
		g.Expect(pods[0].Status.ContainerStatuses).NotTo(BeEmpty(), "control plane pod %s has no container statuses yet", pods[0].Name)
		for _, container := range pods[0].Status.ContainerStatuses {
			g.Expect(container.Ready).To(BeTrue(), "container %s of control plane pod %s is not ready", container.Name, pods[0].Name)
		}
	}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutVeryLong).Should(Succeed())
}

// reconnectVCluster connects to the vCluster again and returns the config of
// the new connection. The connection of the suite uses a background proxy
// that stops when the control plane pod stops.
func reconnectVCluster(ctx context.Context, vClusterName, vClusterNamespace, hostKubeconfig string) *rest.Config {
	GinkgoHelper()

	tmpFile, err := os.CreateTemp("", "vcluster-satoken-kubeconfig-*")
	Expect(err).To(Succeed(), "creating temp kubeconfig file")
	Expect(tmpFile.Close()).To(Succeed())
	DeferCleanup(func(_ context.Context) {
		Expect(os.RemoveAll(tmpFile.Name())).To(Succeed(), "removing temp kubeconfig %s", tmpFile.Name())
	})

	connectCmd := connectcmd.ConnectCmd{
		CobraCmd: &cobra.Command{},
		Log:      loftlog.Discard,
		GlobalFlags: &flags.GlobalFlags{
			Namespace: vClusterNamespace,
		},
		ConnectOptions: cli.ConnectOptions{
			// The suite creates the vCluster with the helm driver. A platform
			// login in the local CLI config must not change the connect.
			Driver:               string(cliconfig.HelmDriver),
			KubeConfig:           tmpFile.Name(),
			BackgroundProxy:      true,
			BackgroundProxyImage: constants.GetVClusterImage(),
		},
	}
	// The connect command finds the host cluster through KUBECONFIG. Thus set
	// it to the kubeconfig of the host cluster for the call.
	withKubeconfig(hostKubeconfig, func() {
		Expect(connectCmd.Run(ctx, []string{vClusterName})).To(Succeed(), "vcluster connect after the control plane scale up")
	})

	var vClusterConfig *rest.Config
	Eventually(func(g Gomega) {
		data, err := os.ReadFile(tmpFile.Name())
		g.Expect(err).To(Succeed(), "reading the kubeconfig written by vcluster connect")
		g.Expect(data).NotTo(BeEmpty(), "vcluster connect has not written the kubeconfig yet")

		cfg, err := clientcmd.RESTConfigFromKubeConfig(data)
		g.Expect(err).To(Succeed(), "parsing the kubeconfig written by vcluster connect")
		client, err := kubernetes.NewForConfig(cfg)
		g.Expect(err).To(Succeed(), "building a client from the new kubeconfig")

		_, err = client.CoreV1().ServiceAccounts("default").Get(ctx, "default", metav1.GetOptions{})
		g.Expect(err).To(Succeed(), "vCluster not reachable through the new connection yet")
		vClusterConfig = cfg
	}).WithContext(ctx).WithPolling(constants.PollingInterval).WithTimeout(constants.PollingTimeoutLong).Should(Succeed())

	return vClusterConfig
}

// withKubeconfig runs fn with the KUBECONFIG environment variable set to
// kubeconfig.
func withKubeconfig(kubeconfig string, fn func()) {
	GinkgoHelper()
	previous, had := os.LookupEnv("KUBECONFIG")
	Expect(os.Setenv("KUBECONFIG", kubeconfig)).To(Succeed())
	defer func() {
		if had {
			Expect(os.Setenv("KUBECONFIG", previous)).To(Succeed())
		} else {
			Expect(os.Unsetenv("KUBECONFIG")).To(Succeed())
		}
	}()
	fn()
}
