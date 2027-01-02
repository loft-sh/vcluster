package find

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	clusterv1 "github.com/loft-sh/agentapi/v5/pkg/apis/loft/cluster/v1"
	"github.com/loft-sh/log"
	"github.com/loft-sh/log/survey"
	"github.com/loft-sh/log/terminal"
	"github.com/loft-sh/vcluster/pkg/cli/flags"
	vclusterconfig "github.com/loft-sh/vcluster/pkg/config"
	"github.com/loft-sh/vcluster/pkg/constants"
	"github.com/loft-sh/vcluster/pkg/platform"
	"github.com/loft-sh/vcluster/pkg/platform/kube"
	"github.com/loft-sh/vcluster/pkg/platform/kubeconfig"
	"github.com/loft-sh/vcluster/pkg/platform/sleepmode"
	standaloneutil "github.com/loft-sh/vcluster/pkg/util/standalone"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"

	storagev1 "github.com/loft-sh/api/v5/pkg/apis/storage/v1"
	"github.com/pkg/errors"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

const (
	NonDeletableAnnotation = "loft.sh/non-deletable"
	VirtualClusterSelector = "app=vcluster"
)

type VCluster struct {
	ClientFactory          clientcmd.ClientConfig            `json:"-"`
	Pods                   []corev1.Pod                      `json:"-"`
	Deployment             *appsv1.Deployment                `json:"-"`
	StatefulSet            *appsv1.StatefulSet               `json:"-"`
	VirtualClusterInstance *storagev1.VirtualClusterInstance `json:"-"`
	Created                metav1.Time
	Name                   string
	Namespace              string
	ServiceName            string
	Annotations            map[string]string
	Labels                 map[string]string
	Status                 Status
	Context                string
	Version                string
	IsStandalone           bool
}

type Status string

const (
	StatusRunning          Status = "Running"
	StatusPaused           Status = "Paused"
	StatusWorkloadSleeping Status = "Sleeping (workloads only)"
	StatusScaledDown       Status = "ScaledDown"
	StatusUnknown          Status = "Unknown"
)

// IsRunning returns true if the status of the VCluster object is equal to `Running`
func (v *VCluster) IsRunning() bool {
	return v.Status == StatusRunning
}

type VClusterNotFoundError struct {
	Name string
}

func (e *VClusterNotFoundError) Error() string {
	return fmt.Sprintf("couldn't find vcluster %s", e.Name)
}

func SwitchContext(kubeConfig *clientcmdapi.Config, otherContext string) error {
	if kubeConfig == nil {
		return errors.New("nil kubeconfig")
	}

	kubeConfig.CurrentContext = otherContext
	return clientcmd.ModifyConfig(clientcmd.NewDefaultClientConfigLoadingRules(), *kubeConfig, false)
}

func CurrentContext() (string, *clientcmdapi.Config, error) {
	rawConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{}).RawConfig()
	if err != nil {
		return "", nil, err
	}

	return rawConfig.CurrentContext, &rawConfig, nil
}

func GetPlatformVCluster(ctx context.Context, platformClient platform.Client, name, project string, log log.Logger) (*platform.VirtualClusterInstanceProject, error) {
	platformVClusters, err := platform.ListVClusters(ctx, platformClient, name, project, false)
	if err != nil {
		log.Warnf("Error retrieving platform vclusters: %v", err)
	}

	// figure out what we want to return
	if len(platformVClusters) == 0 {
		return nil, &VClusterNotFoundError{Name: name}
	} else if len(platformVClusters) == 1 {
		return platformVClusters[0], nil
	}

	// check if terminal
	if !terminal.IsTerminalIn {
		return nil, fmt.Errorf("multiple vclusters with name %s found, please specify a project via --project to select the correct one", name)
	}

	// ask a question
	questionOptionsUnformatted := [][]string{}
	for _, vCluster := range platformVClusters {
		questionOptionsUnformatted = append(questionOptionsUnformatted, []string{name, vCluster.Project.Name})
	}
	questionOptions := FormatOptions("Name: %s | Project: %s", questionOptionsUnformatted)
	selectedVCluster, err := log.Question(&survey.QuestionOptions{
		Question:     "Please choose a virtual cluster to use",
		DefaultValue: questionOptions[0],
		Options:      questionOptions,
	})
	if err != nil {
		return nil, err
	}

	// match answer
	for idx, s := range questionOptions {
		if s == selectedVCluster {
			return platformVClusters[idx], nil
		}
	}

	return nil, fmt.Errorf("unexpected error searching for selected virtual cluster")
}

func GetVCluster(ctx context.Context, context, name, namespace string, log log.Logger) (*VCluster, error) {
	if name == "" {
		return nil, fmt.Errorf("please specify a name")
	}

	// list virtual clusters
	ossVClusters, err := ListVClusters(ctx, context, name, namespace, log)
	if err != nil {
		return nil, err
	}

	// figure out what we want to return
	if len(ossVClusters) == 0 {
		return nil, &VClusterNotFoundError{Name: name}
	} else if len(ossVClusters) == 1 {
		return &ossVClusters[0], nil
	}

	// check if terminal
	if !terminal.IsTerminalIn {
		return nil, fmt.Errorf("multiple vclusters with name %s found, please specify a namespace via --namespace to select the correct one", name)
	}

	// ask a question
	questionOptionsUnformatted := [][]string{}
	for _, vCluster := range ossVClusters {
		questionOptionsUnformatted = append(questionOptionsUnformatted, []string{name, vCluster.Namespace})
	}
	questionOptions := FormatOptions("Name: %s | Namespace: %s", questionOptionsUnformatted)
	selectedVCluster, err := log.Question(&survey.QuestionOptions{
		Question:     "Please choose a virtual cluster to use",
		DefaultValue: questionOptions[0],
		Options:      questionOptions,
	})
	if err != nil {
		return nil, err
	}

	// match answer
	for idx, s := range questionOptions {
		if s == selectedVCluster {
			return &ossVClusters[idx], nil
		}
	}

	return nil, fmt.Errorf("unexpected error searching for selected virtual cluster")
}

func (v *VCluster) IsSleeping() bool {
	return sleepmode.IsSleeping(v)
}

// GetAnnotations implements Annotated
func (v *VCluster) GetAnnotations() map[string]string {
	return v.Annotations
}

// GetLabels implements Labeled
func (v *VCluster) GetLabels() map[string]string {
	return v.Labels
}

// HasPreventDeletionEnabled returns true if the virtual cluster has "Prevent Deletion" enabled in the platform, otherwise
// it returns false.
// This check works only when:
//   - you are running vcluster CLI while connected to the host cluster where VirtualClusterInstance resource is available, or
//   - for clusters that are created or updated with platform version 4.3.0 or newer.
func (v *VCluster) HasPreventDeletionEnabled() bool {
	if v.VirtualClusterInstance != nil {
		// When the vcluster CLI has access to the VirtualClusterInstance resource, we check if the loft.sh/non-deletable
		// annotation is set there.
		// This check does not work when accessing the virtual cluster from a connected host cluster, because VirtualClusterInstance
		// resource is not present on the connected host cluster.
		if nonDeletable, ok := v.VirtualClusterInstance.Annotations[NonDeletableAnnotation]; ok && nonDeletable == "true" {
			return true
		}
	}
	// In cases when the vcluster CLI does not have access to the VirtualClusterInstance resource, we check if the
	// loft.sh/non-deletable annotation is set on the vcluster StatefulSet/Deployment.
	// This check works only if the virtual cluster is created or updated with a platform version 4.3.0 or newer.
	if nonDeletable, ok := v.Annotations[NonDeletableAnnotation]; ok && nonDeletable == "true" {
		return true
	}
	return false
}

func FormatOptions(format string, options [][]string) []string {
	if len(options) == 0 {
		return []string{}
	}

	columnLengths := make([]int, len(options[0]))
	for _, row := range options {
		for i, column := range row {
			if len(column) > columnLengths[i] {
				columnLengths[i] = len(column)
			}
		}
	}

	retOptions := []string{}
	for _, row := range options {
		columns := []interface{}{}
		for i := range row {
			value := row[i]
			if columnLengths[i] > len(value) {
				value = value + strings.Repeat(" ", columnLengths[i]-len(value))
			}

			columns = append(columns, value)
		}

		retOptions = append(retOptions, fmt.Sprintf(format, columns...))
	}

	return retOptions
}

func ListVClusters(ctx context.Context, context, name, namespace string, log log.Logger) ([]VCluster, error) {
	var err error
	if context == "" {
		var err error
		context, _, err = CurrentContext()
		if err != nil {
			return nil, err
		}
	}
	kubeClient, err := CreateKubeClient(context)
	if err != nil {
		return nil, fmt.Errorf("failed to create kube client: %w", err)
	}

	vClusters, err := ListOSSVClusters(ctx, kubeClient, context, name, namespace)
	if err != nil {
		log.Warnf("Error retrieving vclusters: %v", err)
	}

	// check if VirtualClusterInstances CRD exists
	virtualClusterInstanceAvailable, err := isVirtualClusterInstanceResourceAvailable(kubeClient.Discovery())
	if !virtualClusterInstanceAvailable {
		// VirtualClusterInstances CRD not found. This usually the case with OSS vCluster.
		if err != nil {
			log.Warnf("Error when checking if VirtualClusterInstance resources are available: %v", err)
		}
		log.Debug("VirtualClusterInstance resources are not available on the server.")
		return vClusters, nil
	}

	listOptions := metav1.ListOptions{}
	if name != "" {
		listOptions.FieldSelector = "metadata.name=" + name
	}
	// Find virtual cluster instances, so we can pair them with OSS virtual clusters.
	virtualClusterInstancesList, err := kubeClient.Loft().StorageV1().VirtualClusterInstances("").List(ctx, listOptions)
	if kerrors.IsForbidden(err) {
		log.Debug("user does not have permission to list VirtualClusterInstances")
		return vClusters, nil
	} else if err != nil {
		return nil, fmt.Errorf("failed to list virtual cluster instances: %w", err)
	}
	virtualClusterInstances := map[string]*storagev1.VirtualClusterInstance{}
	for _, virtualClusterInstance := range virtualClusterInstancesList.Items {
		vClusterNamespacedName := types.NamespacedName{
			Namespace: virtualClusterInstance.Spec.ClusterRef.Namespace,
			Name:      virtualClusterInstance.Spec.ClusterRef.VirtualCluster,
		}.String()
		virtualClusterInstances[vClusterNamespacedName] = &virtualClusterInstance
	}

	// Pair found VirtualClusterInstances with OSS virtual clusters.
	for i := range vClusters {
		namespacedName := types.NamespacedName{
			Namespace: vClusters[i].Namespace,
			Name:      vClusters[i].Name,
		}.String()
		if virtualClusterInstance, ok := virtualClusterInstances[namespacedName]; ok {
			vClusters[i].VirtualClusterInstance = virtualClusterInstance
		}
	}

	return vClusters, nil
}

func ListOSSVClusters(ctx context.Context, kubeClient kube.Interface, context, name, namespace string) ([]VCluster, error) {
	var err error

	timeout := time.Minute
	vClusterName, _, vClusterContext := VClusterFromContext(context)
	if vClusterName != "" {
		timeout = time.Second * 5
	}

	vclusters, err := findInContext(ctx, kubeClient, context, name, namespace, timeout)
	if err != nil && vClusterName == "" {
		return nil, errors.Wrap(err, "find vcluster")
	}

	if vClusterName != "" {
		parentContextClient, err := CreateKubeClient(vClusterContext)
		if err != nil {
			logger := log.GetInstance()
			logger.Warn("parent context unreachable - No vClusters listed from parent context")
		} else {
			parentContextVClusters, err := findInContext(ctx, parentContextClient, vClusterContext, name, namespace, time.Minute)
			if err != nil {
				return nil, errors.Wrap(err, "find vcluster")
			}

			vclusters = append(vclusters, parentContextVClusters...)
		}
	}

	return vclusters, nil
}

func VClusterContextName(vClusterName string, vClusterNamespace string, currentContext string) string {
	return "vcluster_" + vClusterName + "_" + vClusterNamespace + "_" + currentContext
}

func VClusterPlatformContextName(vClusterName string, projectName string, currentContext string) string {
	return "vcluster-platform_" + vClusterName + "_" + projectName + "_" + currentContext
}

func VClusterDockerFromContext(originalContext string) (name string, context string) {
	if !strings.HasPrefix(originalContext, "vcluster-docker_") {
		return "", ""
	}

	splitted := strings.Split(originalContext, "_")
	// vcluster-docker_<name>
	if len(splitted) == 2 {
		return splitted[1], ""
	}

	return "", ""
}

func VClusterPlatformFromContext(originalContext string) (name string, project string, context string) {
	if !strings.HasPrefix(originalContext, "vcluster-platform_") {
		return "", "", ""
	}

	splitted := strings.Split(originalContext, "_")
	// vcluster-pro_<name>_<namespace>_<context>
	if len(splitted) >= 4 {
		return splitted[1], splitted[2], strings.Join(splitted[3:], "_")
	}

	// we don't know for sure, but most likely specified custom vcluster context name
	return originalContext, "", ""
}

// ResolveConnectedProject derives the platform project from the current kubeconfig
// connection and verifies it points at a valid platform vCluster.
func ResolveConnectedProject(ctx context.Context, platformClient platform.Client, globalFlags *flags.GlobalFlags, log log.Logger) (string, error) {
	project, vClusterName, err := DetectPlatformConnectionFromKubeconfig(globalFlags)
	if err != nil {
		return "", err
	}
	if project == "" {
		return "", fmt.Errorf("current kubeconfig context is not a platform vCluster connection (connect via \"vcluster connect <name> --project <project>\")")
	}
	if vClusterName == "" {
		return "", fmt.Errorf("cannot determine vCluster name from kubeconfig for project %q", project)
	}

	if _, err := GetPlatformVCluster(ctx, platformClient, vClusterName, project, log); err != nil {
		return "", fmt.Errorf("get platform vCluster %s: %w", vClusterName, err)
	}
	return project, nil
}

// DetectPlatformConnectionFromKubeconfig resolves project and vCluster name from the active kubeconfig.
// The platform proxy server URL is preferred over context name parsing.
func DetectPlatformConnectionFromKubeconfig(globalFlags *flags.GlobalFlags) (project, vClusterName string, err error) {
	kubeClientConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{
		CurrentContext: globalFlags.Context,
	})

	rawConfig, err := kubeClientConfig.RawConfig()
	if err != nil {
		return "", "", fmt.Errorf("load kubeconfig: %w", err)
	}

	currentContext := rawConfig.CurrentContext
	if globalFlags.Context != "" {
		currentContext = globalFlags.Context
	}

	restConfig, err := kubeClientConfig.ClientConfig()
	if err != nil {
		return "", "", fmt.Errorf("load kubeconfig: %w", err)
	}

	if project, vClusterName, ok := parsePlatformVirtualClusterFromServer(restConfig.Host); ok {
		return project, vClusterName, nil
	}

	if name, project, ok := kubeconfig.ParseVirtualClusterInstanceContextName(currentContext); ok {
		return project, name, nil
	}

	name, project, _ := VClusterPlatformFromContext(currentContext)
	if project != "" {
		return project, name, nil
	}

	return "", "", nil
}

// parsePlatformVirtualClusterFromServer extracts project and vCluster name from a platform proxy URL:
// .../kubernetes/project/{project}/virtualcluster/{name}
func parsePlatformVirtualClusterFromServer(host string) (project, vClusterName string, ok bool) {
	if host == "" {
		return "", "", false
	}

	serverURL := host
	if !strings.Contains(serverURL, "://") {
		serverURL = "https://" + serverURL
	}

	u, err := url.Parse(serverURL)
	if err != nil {
		return "", "", false
	}

	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+4 < len(parts); i++ {
		if parts[i] == "kubernetes" && parts[i+1] == "project" && parts[i+3] == "virtualcluster" {
			return parts[i+2], parts[i+4], true
		}
	}

	return "", "", false
}

var NonAllowedCharactersRegEx = regexp.MustCompile(`[^a-zA-Z0-9\-_]+`)

func VClusterConnectBackgroundProxyName(vClusterName string, vClusterNamespace string, currentContext string) string {
	return NonAllowedCharactersRegEx.ReplaceAllString(VClusterContextName(vClusterName, vClusterNamespace, currentContext)+"_background_proxy", "")
}

func VClusterFromContext(originalContext string) (name string, namespace string, context string) {
	if !strings.HasPrefix(originalContext, "vcluster_") {
		return "", "", ""
	}

	splitted := strings.Split(originalContext, "_")
	// vcluster_<name>_<namespace>_<context>
	if len(splitted) >= 4 {
		return splitted[1], splitted[2], strings.Join(splitted[3:], "_")
	}

	// we don't know for sure, but most likely specified custom vcluster context name
	return originalContext, "", ""
}

func findInContext(ctx context.Context, kubeClient kube.Interface, context, name, namespace string, timeout time.Duration) ([]VCluster, error) {
	vclusters := []VCluster{}
	kubeClientConfig := createKubeClientConfig(context)

	// statefulset based vclusters
	statefulSets, err := getStatefulSets(ctx, kubeClient, namespace, kubeClientConfig, timeout)
	if err != nil {
		return nil, err
	}
	for _, p := range statefulSets.Items {
		if release, ok := p.Labels["release"]; ok {
			if name != "" && name != release {
				continue
			}
			vCluster, err := getVCluster(ctx, &p, context, release, kubeClient, kubeClientConfig)
			if err != nil {
				logger := log.GetInstance()
				logger.Debugf("Error getting vCluster %s: %v", release, err)
				continue
			}
			vCluster.StatefulSet = &p
			vCluster.Context = context
			vclusters = append(vclusters, vCluster)
		}
	}

	// deployment based vclusters
	deployments, err := getDeployments(ctx, kubeClient, namespace, kubeClientConfig, timeout)
	if err != nil {
		return nil, err
	}
	for _, p := range deployments.Items {
		if release, ok := p.Labels["release"]; ok {
			if name != "" && name != release {
				continue
			}

			vCluster, err := getVCluster(ctx, &p, context, release, kubeClient, kubeClientConfig)
			if err != nil {
				logger := log.GetInstance()
				logger.Debugf("Error getting vCluster %s: %v", release, err)
				continue
			}

			vCluster.Deployment = &p
			vCluster.Context = context
			vclusters = append(vclusters, vCluster)
		}
	}

	return vclusters, nil
}

func getVCluster(ctx context.Context, object client.Object, context, release string, client kube.Interface, kubeClientConfig clientcmd.ClientConfig) (VCluster, error) {
	namespace := object.GetNamespace()
	created := object.GetCreationTimestamp()
	releaseName := ""
	status := ""
	version := ""
	var pods []corev1.Pod

	if object.GetAnnotations()[constants.PausedAnnotation(false)] == "true" ||
		object.GetLabels()[sleepmode.Label] == "true" {
		status = string(StatusPaused)
	} else {
		releaseName = "release=" + release
	}

	if status == "" {
		// Workload sleepmode cannot modify/annotate the VirtualClusterInstance, StatefulSet, or Deployment so it
		// sets a sleep type on the config secret.  Check that here.
		sec, err := getConfigSecret(ctx, client, kubeClientConfig, namespace, release)
		if err == nil {
			if _, ok := sec.Annotations[clusterv1.SleepModeSleepTypeAnnotation]; ok {
				status = string(StatusWorkloadSleeping)
			}
		}
	}

	if status == "" {
		podList, err := getPods(ctx, client, kubeClientConfig, namespace, releaseName)
		if err != nil {
			return VCluster{}, err
		}
		pods = podList.Items

		if len(podList.Items) > 0 {
			for _, pod := range podList.Items {
				status = GetPodStatus(&pod)
			}
		} else if isScaledDown(object) {
			status = string(StatusScaledDown)
		}
	}

	switch vclusterObject := object.(type) {
	case *appsv1.StatefulSet:
		for _, container := range vclusterObject.Spec.Template.Spec.Containers {
			if container.Name == "syncer" {
				version = imageTag(container.Image)
				break
			}
		}
	case *appsv1.Deployment:
		for _, container := range vclusterObject.Spec.Template.Spec.Containers {
			if container.Name == "syncer" {
				version = imageTag(container.Image)
				break
			}
		}
	}

	return VCluster{
		Name:          release,
		Namespace:     namespace,
		Annotations:   object.GetAnnotations(),
		Labels:        object.GetLabels(),
		Status:        Status(status),
		Created:       created,
		Context:       context,
		Version:       version,
		ClientFactory: kubeClientConfig,
		Pods:          pods,
	}, nil
}

// imageTag returns the tag of an image reference, or "" if it has none. A
// registry port and a digest contain ":" too.
func imageTag(image string) string {
	image, _, _ = strings.Cut(image, "@")
	_, tag, _ := strings.Cut(image[strings.LastIndex(image, "/")+1:], ":")
	return tag
}

func getPods(ctx context.Context, client kube.Interface, kubeClientConfig clientcmd.ClientConfig, namespace, podSelector string) (*corev1.PodList, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second*30)
	defer cancel()

	podList, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: VirtualClusterSelector + "," + podSelector,
	})
	if err != nil {
		if kerrors.IsForbidden(err) {
			// try the current namespace instead
			if namespace, err = getAccessibleNS(kubeClientConfig); err != nil {
				return nil, err
			}
			return client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
				LabelSelector: VirtualClusterSelector,
			})
		}
		return nil, err
	}
	return podList, nil
}

func getConfigSecret(ctx context.Context, client kube.Interface, kubeClientConfig clientcmd.ClientConfig, namespace, releaseName string) (*corev1.Secret, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second*30)
	defer cancel()

	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, "vc-config-"+releaseName, metav1.GetOptions{})
	if err != nil {
		if kerrors.IsForbidden(err) {
			// try the current namespace instead
			if namespace, err = getAccessibleNS(kubeClientConfig); err != nil {
				return nil, err
			}
			return client.CoreV1().Secrets(namespace).Get(ctx, releaseName, metav1.GetOptions{})
		}
		return nil, err
	}
	return secret, nil
}

func getDeployments(ctx context.Context, client kube.Interface, namespace string, kubeClientConfig clientcmd.ClientConfig, timeout time.Duration) (*appsv1.DeploymentList, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	deploymentList, err := client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: VirtualClusterSelector,
	})
	if err != nil {
		if kerrors.IsForbidden(err) {
			// try the current namespace instead
			if namespace, err = getAccessibleNS(kubeClientConfig); err != nil {
				return nil, err
			}
			return client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{
				LabelSelector: VirtualClusterSelector,
			})
		}
		return nil, err
	}
	return deploymentList, nil
}

func getStatefulSets(ctx context.Context, client kube.Interface, namespace string, kubeClientConfig clientcmd.ClientConfig, timeout time.Duration) (*appsv1.StatefulSetList, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	statefulSetList, err := client.AppsV1().StatefulSets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: VirtualClusterSelector,
	})
	if err != nil {
		if kerrors.IsForbidden(err) {
			if namespace, err = getAccessibleNS(kubeClientConfig); err != nil {
				return nil, err
			}
			return client.AppsV1().StatefulSets(namespace).List(ctx, metav1.ListOptions{
				LabelSelector: VirtualClusterSelector,
			})
		}
		return nil, err
	}
	return statefulSetList, nil
}

func getAccessibleNS(kubeClientConfig clientcmd.ClientConfig) (string, error) {
	// try the current namespace instead
	namespace, _, err := kubeClientConfig.Namespace()
	if err != nil {
		return "", err
	} else if namespace == "" {
		namespace = "default"
	}
	return namespace, nil
}

// GetPodStatus returns the pod status as a string
// Taken from https://github.com/kubernetes/kubernetes/pkg/printers/internalversion/printers.go
func GetPodStatus(pod *corev1.Pod) string {
	reason := string(pod.Status.Phase)
	if pod.Status.Reason != "" {
		reason = pod.Status.Reason
	}
	initializing := false
	for i := range pod.Status.InitContainerStatuses {
		container := pod.Status.InitContainerStatuses[i]
		switch {
		case container.State.Terminated != nil && container.State.Terminated.ExitCode == 0:
			continue
		case container.State.Terminated != nil:
			// initialization is failed
			if len(container.State.Terminated.Reason) == 0 {
				if container.State.Terminated.Signal != 0 {
					reason = fmt.Sprintf("Init:Signal:%d", container.State.Terminated.Signal)
				} else {
					reason = fmt.Sprintf("Init:ExitCode:%d", container.State.Terminated.ExitCode)
				}
			} else {
				reason = "Init:" + container.State.Terminated.Reason
			}
			initializing = true
		case container.State.Waiting != nil && len(container.State.Waiting.Reason) > 0 && container.State.Waiting.Reason != "PodInitializing":
			reason = "Init:" + container.State.Waiting.Reason
			initializing = true
		default:
			reason = fmt.Sprintf("Init:%d/%d", i, len(pod.Spec.InitContainers))
			initializing = true
		}
		break
	}
	if !initializing {
		hasRunning := false
		for i := len(pod.Status.ContainerStatuses) - 1; i >= 0; i-- {
			container := pod.Status.ContainerStatuses[i]
			if container.State.Waiting != nil && container.State.Waiting.Reason != "" {
				reason = container.State.Waiting.Reason
			} else if container.State.Terminated != nil && container.State.Terminated.Reason != "" {
				reason = container.State.Terminated.Reason
			} else if container.State.Terminated != nil && container.State.Terminated.Reason == "" {
				if container.State.Terminated.Signal != 0 {
					reason = fmt.Sprintf("Signal:%d", container.State.Terminated.Signal)
				} else {
					reason = fmt.Sprintf("ExitCode:%d", container.State.Terminated.ExitCode)
				}
			} else if container.Ready && container.State.Running != nil {
				hasRunning = true
			}
		}
		// change pod status back to "Running" if there is at least one container still reporting as "Running" status
		if reason == "Completed" && hasRunning {
			reason = "Running"
		}
	}
	if pod.DeletionTimestamp != nil && pod.Status.Reason == "NodeLost" {
		reason = "Unknown"
	} else if pod.DeletionTimestamp != nil {
		reason = "Terminating"
	}
	return reason
}

// isScaledDown returns true if the workload's desired replica count is 0.
// This distinguishes an intentional scale-down from a transient state where
// pods are temporarily absent (e.g., during startup or rollout).
func isScaledDown(object client.Object) bool {
	switch o := object.(type) {
	case *appsv1.StatefulSet:
		return o.Spec.Replicas != nil && *o.Spec.Replicas == 0
	case *appsv1.Deployment:
		return o.Spec.Replicas != nil && *o.Spec.Replicas == 0
	}
	return false
}

// GetStandaloneVCluster returns a vCluster for a standalone installation on the
// current host. Detection relies on the systemd service file existing on the
// local filesystem, so this only works when the CLI runs on the same host as
// the vCluster standalone. Returns nil, nil when standalone is not detected.
func GetStandaloneVCluster() (*VCluster, error) {
	unitData, found, err := standaloneutil.DetectStandaloneHost()
	if err != nil {
		return nil, fmt.Errorf("detect standalone host: %w", err)
	}
	if !found {
		//nolint:nilnil
		return nil, nil
	}

	vConfig, err := vclusterconfig.LoadStandaloneConfig("", nil)
	if err != nil {
		return nil, fmt.Errorf("load standalone config: %w", err)
	}
	kubeClientConfig, err := getStandaloneKubeClientConfig(vConfig)
	if err != nil {
		return nil, err
	}

	version := standaloneutil.ParseEnvFromSystemdUnit(unitData, "VCLUSTER_VERSION")

	// Use the systemd unit file's modification time as a proxy for cluster creation time.
	fi, err := os.Stat(constants.VClusterStandaloneSystemdUnitFile)
	if err != nil {
		return nil, fmt.Errorf("stat standalone unit file: %w", err)
	}
	created := metav1.NewTime(fi.ModTime())

	// Check if the systemd service is actually running.
	cmdOut, err := exec.Command("systemctl", "is-active", constants.VClusterStandaloneSystemdServiceName).Output()
	status := parseSystemdActiveStatus(cmdOut, err)

	return &VCluster{
		Name:          vConfig.Name,
		Namespace:     constants.VClusterStandaloneSnapshotNamespace,
		ClientFactory: kubeClientConfig,
		Created:       created,
		Version:       version,
		Status:        status,
		IsStandalone:  true,
	}, nil
}

// parseSystemdActiveStatus interprets the output of `systemctl is-active` and
// returns StatusRunning only when the command succeeded and reported "active".
// Any error or other output is treated as StatusUnknown.
func parseSystemdActiveStatus(cmdOut []byte, err error) Status {
	if err == nil && strings.TrimSpace(string(cmdOut)) == "active" {
		return StatusRunning
	}
	return StatusUnknown
}

// isVirtualClusterInstanceResourceAvailable checks if VirtualClusterInstance resources from storage.loft.sh/v1 exist
// on the server.
func isVirtualClusterInstanceResourceAvailable(discoveryClient discovery.DiscoveryInterface) (bool, error) {
	resources, err := discoveryClient.ServerResourcesForGroupVersion(storagev1.SchemeGroupVersion.String())
	if kerrors.IsNotFound(err) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("failed to retrieve server resources for group/version '%s': %w", storagev1.GroupVersion.String(), err)
	}

	for _, resource := range resources.APIResources {
		if strings.ToLower(resource.Name) == "virtualclusterinstances" {
			return true, nil
		}
	}
	return false, nil
}
