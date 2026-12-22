package config

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/invopop/jsonschema"
	"github.com/loft-sh/api/v5/pkg/vclusterconfig"
	yamlv3 "gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

//go:embed values.yaml
var Values string

var ErrInvalidConfig = errors.New("invalid config")

// NewDefaultConfig creates a new config based on the values.yaml, including all default values.
func NewDefaultConfig() (*Config, error) {
	retConfig := &Config{}
	if err := yaml.Unmarshal([]byte(Values), retConfig); err != nil {
		return nil, err
	}

	platformConfig := vclusterconfig.NewDefaultPlatformConfig()
	retConfig.Sleep = platformConfig.Sleep
	retConfig.Snapshots = platformConfig.Snapshots
	retConfig.Deletion = platformConfig.Deletion
	retConfig.Platform = platformConfig.Platform

	return retConfig, nil
}

// Config is the vCluster config. This struct describes valid Helm values for vCluster as well as configuration used by the vCluster binary itself.
type Config struct {
	// Global sets global values shared across all (sub)charts.
	Global any `json:"global,omitempty"`

	// ExportKubeConfig configures how vCluster should export the cluster's kubeConfig file.
	ExportKubeConfig ExportKubeConfig `json:"exportKubeConfig,omitempty"`

	// Sync configures how to sync resources from the cluster to control plane cluster and back.
	Sync Sync `json:"sync,omitempty"`

	// Integrations configures vCluster integrations with other operators or tools running on the control plane cluster.
	Integrations Integrations `json:"integrations,omitempty"`

	// Deploy configures components that vCluster deploys into the cluster, such as kube-proxy, CNI, CSI and metrics server.
	Deploy Deploy `json:"deploy,omitempty"`

	// Networking configures networking options related to the cluster.
	Networking Networking `json:"networking,omitempty"`

	// Policies configures policies to enforce for the cluster deployment as well as within the cluster.
	Policies Policies `json:"policies,omitempty"`

	// ControlPlane configures the cluster's control plane components and their deployment.
	ControlPlane ControlPlane `json:"controlPlane,omitempty"`

	// PrivateNodes configures vCluster private nodes mode.
	PrivateNodes PrivateNodes `json:"privateNodes,omitempty"`

	// RBAC configures RBAC options for the cluster.
	RBAC RBAC `json:"rbac,omitempty"`

	// Plugins defines which vCluster plugins to load.
	Plugins map[string]Plugins `json:"plugins,omitempty"`

	// Experimental configures experimental features for vCluster. Configuration here might change, so be careful with this.
	Experimental Experimental `json:"experimental,omitempty"`

	// Telemetry configures telemetry gathered about vCluster usage.
	Telemetry Telemetry `json:"telemetry,omitempty"`

	// ServiceCIDR sets the service CIDR for the cluster, overriding automatic detection.
	//
	// Deprecated: vCluster detects the service CIDR automatically. With private nodes, use networking.serviceCIDR instead.
	ServiceCIDR string `json:"serviceCIDR,omitempty"`

	// Pro specifies whether to use vCluster Pro.
	//
	// Deprecated: This is automatically inferred in newer versions.
	Pro bool `json:"pro,omitempty"`

	// Plugin specifies which vCluster plugins to enable.
	//
	// Deprecated: Use "plugins" instead.
	Plugin map[string]Plugin `json:"plugin,omitempty"`

	// Logging provides structured logging options.
	Logging *Logging `json:"logging,omitempty"`

	// Sleep configures automatically putting the cluster to sleep.
	Sleep *vclusterconfig.Sleep `json:"sleep,omitempty"`

	// Snapshots configures automatic snapshots of the cluster.
	Snapshots *vclusterconfig.Snapshots `json:"snapshots,omitempty"`

	// Deletion configures automatic deletion of the cluster.
	Deletion *vclusterconfig.Deletion `json:"deletion,omitempty"`

	// Platform configures vCluster Platform specific settings.
	Platform *vclusterconfig.Platform `json:"platform,omitempty"`
}

// PrivateNodes enables private nodes for vCluster. When turned on, vCluster will not sync resources to the control plane cluster
// and instead act as a hosted control plane into which actual worker nodes can be joined via kubeadm or cluster api.
type PrivateNodes struct {
	// Enabled enables dedicated nodes.
	Enabled bool `json:"enabled,omitempty"`

	// Kubelet configures the kubelet for all nodes.
	Kubelet Kubelet `json:"kubelet,omitempty"`

	// AutoUpgrade configures auto upgrade.
	AutoUpgrade AutoUpgrade `json:"autoUpgrade,omitempty"`

	// JoinNode configures settings specifically used during joining the node (see "kubeadm join").
	JoinNode JoinConfiguration `json:"joinNode,omitempty"`

	// AutoNodes configures auto nodes.
	AutoNodes []PrivateNodesAutoNodes `json:"autoNodes,omitempty"`

	// VPN configures the private nodes vpn. This can be used to connect the private nodes to the control plane or
	// connect the private nodes to each other if they are not running in the same network. Platform connection is required for the vpn to work.
	VPN PrivateNodesVPN `json:"vpn,omitempty"`

	// Daemon configures the private nodes daemon that is deployed on the nodes.
	Daemon PrivateNodesDaemon `json:"daemon,omitempty"`

	// DefaultProfile sets the name of a NodeProfile applied to nodes joining this cluster that do not select one explicitly. Overridden by per-pool or per-node selection. Requires a platform connection to resolve.
	DefaultProfile string `json:"defaultProfile,omitempty"`
}

type PrivateNodesDaemon struct {
	// Enabled enables the private nodes daemon.
	Enabled bool `json:"enabled,omitempty"`

	// ControlPlaneLoadBalancer configures the control plane load balancer. This is used to load balance the control plane traffic on the node to the control plane nodes.
	// This is useful to achieve true high availability for the control plane without having to deploy a separate load balancer.
	ControlPlaneLoadBalancer ControlPlaneLoadBalancer `json:"controlPlaneLoadBalancer,omitempty"`
}

type ControlPlaneLoadBalancer struct {
	// Enabled enables the control plane load balancer. The control plane load balancer is used to load balance the control plane traffic on the node to the control plane nodes.
	Enabled bool `json:"enabled,omitempty"`

	// KubeProxy determines whether the kube proxy should be proxied through the control plane load balancer as well.
	KubeProxy bool `json:"kubeProxy,omitempty"`

	// Port defines the port for the control plane load balancer.
	Port int `json:"port,omitempty"`
}

type CloudControllerManager struct {
	// Enabled enables the embedded cloud controller manager. This defaults to true, but can be disabled if you want to use
	// an external cloud controller manager such as AWS or GCP. The cloud controller manager is responsible for setting the node's ip addresses as well
	// as the provider id for the node and other node metadata.
	Enabled bool `json:"enabled,omitempty"`

	// KubeOvn configures the kube-ovn integration of the embedded cloud controller manager. When enabled, services of
	// type LoadBalancer are translated into kube-ovn RouterLBRule and OvnEip resources in the control plane cluster.
	KubeOvn KubeOvnCloudControllerManager `json:"kubeOvn,omitempty" product:"pro"`
}

func (c CloudControllerManager) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(c))
}

type KubeOvnCloudControllerManager struct {
	// Enabled enables the kube-ovn integration of the embedded cloud controller manager. This requires kube-ovn to be
	// deployed in the control plane cluster and private nodes to be enabled.
	Enabled bool `json:"enabled,omitempty"`

	// VPC sets the name of the kube-ovn VPC that the integration operates on. It is shared by loadBalancers and podRoutes.
	VPC string `json:"vpc,omitempty"`

	// LoadBalancers configures translating services of type LoadBalancer into kube-ovn resources in the control plane cluster.
	LoadBalancers KubeOvnLoadBalancers `json:"loadBalancers,omitempty"`

	// PodRoutes creates routes for the nodes' podCIDRs in the VPC, which enables direct routing for LoadBalancers.
	PodRoutes KubeOvnPodRoutes `json:"podRoutes,omitempty"`
}

type KubeOvnLoadBalancers struct {
	// ExternalSubnet sets the name of the kube-ovn subnet that the load balancer VIPs are allocated from.
	ExternalSubnet string `json:"externalSubnet,omitempty"`

	// BackendSubnet sets the name of a kube-ovn subnet in the load balancer's VPC. It is stamped as the
	// generated Service's ovn.kubernetes.io/logical_switch so kube-ovn places the VIP on the VPC's
	// load balancer; the value only needs to be a real subnet in that VPC.
	BackendSubnet string `json:"backendSubnet,omitempty"`
}

type KubeOvnPodRoutes struct {
	// Enabled selects direct-to-pod mode, preserving the client source IP.
	Enabled bool `json:"enabled,omitempty"`
}

type PrivateNodesVPN struct {
	// Enabled enables the private nodes vpn.
	Enabled bool `json:"enabled,omitempty"`

	// NodeToNode configures the node to node vpn. This can be used to connect the private nodes to each other if they are not running in the same network.
	NodeToNode PrivateNodesVPNNodeToNode `json:"nodeToNode,omitempty"`
}

type PrivateNodesVPNNodeToNode struct {
	// Enabled enables the node to node vpn.
	Enabled bool `json:"enabled,omitempty"`
}

// PrivateNodesAutoNodes defines auto nodes.
type PrivateNodesAutoNodes struct {
	// Provider sets the node provider of the nodes in this pool.
	Provider string `json:"provider,omitempty" jsonschema:"required"`

	// Properties sets the node provider properties. This is a simple key value map and can contain things
	// like region, subscription, etc. that is then used by the node provider to create the nodes and node environment.
	Properties map[string]string `json:"properties,omitempty"`

	// Static defines static node pools. Static node pools have a fixed size and are not scaled automatically.
	Static []StaticNodePool `json:"static,omitempty"`

	// Dynamic defines dynamic node pools. Dynamic node pools are scaled automatically based on the requirements within the cluster.
	// Karpenter is used under the hood to handle the scheduling of the nodes.
	Dynamic []DynamicNodePool `json:"dynamic,omitempty"`
}

type DynamicNodePool struct {
	// Name sets the name of this NodePool.
	Name string `json:"name" jsonschema:"required"`

	// Properties sets extra properties that will be set directly on the node claim.
	Properties map[string]string `json:"properties,omitempty"`

	// NodeTypeSelector filters the types of nodes that can be provisioned by this pool.
	// All requirements must be met for a node type to be eligible.
	NodeTypeSelector []Requirement `json:"nodeTypeSelector,omitempty"`

	// Taints sets the taints to apply to the nodes in this pool.
	Taints []KubeletJoinTaint `json:"taints,omitempty"`

	// NodeLabels sets the labels to apply to the nodes in this pool.
	NodeLabels map[string]string `json:"nodeLabels,omitempty"`

	// Limits specifies the maximum resources that can be provisioned by this node pool,
	// mapping to the 'limits' field in Karpenter's NodePool API.
	Limits map[string]string `json:"limits,omitempty"`

	// Disruption configures the parameters that relate to Karpenter's disruption logic.
	Disruption DynamicNodePoolDisruption `json:"disruption,omitempty"`

	// TerminationGracePeriod sets the maximum duration the controller will wait before forcefully deleting the pods on a node, measured from when deletion is first initiated.
	//
	// Warning: this feature takes precedence over a Pod's terminationGracePeriodSeconds value, and bypasses any blocked PDBs or the karpenter.sh/do-not-disrupt annotation.
	//
	// This field is intended to be used by cluster administrators to enforce that nodes can be cycled within a given time period.
	// When set, drifted nodes will begin draining even if there are pods blocking eviction. Draining will respect PDBs and the do-not-disrupt annotation until the TGP is reached.
	//
	// Karpenter will preemptively delete pods so their terminationGracePeriodSeconds align with the node's terminationGracePeriod.
	// If a pod would be terminated without being granted its full terminationGracePeriodSeconds prior to the node timeout,
	// that pod will be deleted at T = node timeout - pod terminationGracePeriodSeconds.
	//
	// The feature can also be used to allow maximum time limits for long-running jobs which can delay node termination with preStop hooks.
	// Defaults to 30s. Set to Never to wait indefinitely for pods to be drained.
	TerminationGracePeriod string `json:"terminationGracePeriod,omitempty"`

	// ExpireAfter sets the amount of time a Node can live on the cluster before being removed.
	ExpireAfter string `json:"expireAfter,omitempty"`

	// Weight sets the weight of this node pool.
	Weight int `json:"weight,omitempty"`

	// Profile references a NodeProfile applied to nodes created by this pool.
	Profile string `json:"profile,omitempty"`
}

type DynamicNodePoolDisruption struct {
	// ConsolidateAfter sets the duration the controller will wait
	// before attempting to terminate nodes that are underutilized.
	// Refer to ConsolidationPolicy for how underutilization is considered.
	ConsolidateAfter string `json:"consolidateAfter,omitempty"`

	// ConsolidationPolicy describes which nodes Karpenter can disrupt through its consolidation
	// algorithm. This policy defaults to "WhenEmptyOrUnderutilized" if not specified.
	ConsolidationPolicy string `json:"consolidationPolicy,omitempty"`

	// Budgets defines a list of Budgets.
	// If there are multiple active budgets, Karpenter uses
	// the most restrictive value. If left undefined,
	// this will default to one budget with a value to 10%.
	Budgets []DynamicNodePoolDisruptionBudget `json:"budgets,omitempty"`
}
type DynamicNodePoolDisruptionBudget struct {
	// Nodes dictates the maximum number of NodeClaims owned by this NodePool
	// that can be terminating at once. This is calculated by counting nodes that
	// have a deletion timestamp set, or are actively being deleted by Karpenter.
	// This field is required when specifying a budget.
	Nodes string `json:"nodes,omitempty"`

	// Schedule specifies when a budget begins being active, following
	// the upstream cronjob syntax. If omitted, the budget is always active.
	// Timezones are not supported.
	Schedule string `json:"schedule,omitempty"`

	// Duration determines how long a Budget is active since each Schedule hit.
	// Only minutes and hours are accepted, as cron does not work in seconds.
	// If omitted, the budget is always active.
	// This is required if Schedule is set.
	Duration string `json:"duration,omitempty"`
}

type StaticNodePool struct {
	// Name sets the name of this static nodePool.
	Name string `json:"name" jsonschema:"required"`

	// Properties sets extra properties that will be set directly on the node claim.
	Properties map[string]string `json:"properties,omitempty"`

	// NodeTypeSelector filters the types of nodes that can be provisioned by this pool.
	// All requirements must be met for a node type to be eligible.
	NodeTypeSelector []Requirement `json:"nodeTypeSelector,omitempty"`

	// Taints sets the taints to apply to the nodes in this pool.
	Taints []KubeletJoinTaint `json:"taints,omitempty"`

	// NodeLabels sets the labels to apply to the nodes in this pool.
	NodeLabels map[string]string `json:"nodeLabels,omitempty"`

	// TerminationGracePeriod sets the maximum duration the controller will wait before forcefully deleting the pods on a node, measured from when deletion is first initiated.
	//
	// Warning: this feature takes precedence over a Pod's terminationGracePeriodSeconds value, and bypasses any blocked PDBs or the karpenter.sh/do-not-disrupt annotation.
	//
	// This field is intended to be used by cluster administrators to enforce that nodes can be cycled within a given time period.
	// When set, drifted nodes will begin draining even if there are pods blocking eviction. Draining will respect PDBs and the do-not-disrupt annotation until the TGP is reached.
	//
	// Karpenter will preemptively delete pods so their terminationGracePeriodSeconds align with the node's terminationGracePeriod.
	// If a pod would be terminated without being granted its full terminationGracePeriodSeconds prior to the node timeout,
	// that pod will be deleted at T = node timeout - pod terminationGracePeriodSeconds.
	//
	// The feature can also be used to allow maximum time limits for long-running jobs which can delay node termination with preStop hooks.
	// Defaults to 30s. Set to Never to wait indefinitely for pods to be drained.
	TerminationGracePeriod string `json:"terminationGracePeriod,omitempty"`

	// Quantity sets the number of desired nodes in this pool.
	Quantity int `json:"quantity" jsonschema:"required"`

	// Profile references a NodeProfile applied to nodes created by this pool.
	Profile string `json:"profile,omitempty"`
}

// KarpenterRequirement defines a scheduling requirement for a dynamic node pool.
// It corresponds to an entry in the 'requirements' list of a Karpenter NodePool.
type Requirement struct {
	// Property sets the property on the node type to select.
	Property string `json:"property" jsonschema:"required"`

	// Operator sets the comparison operator, such as "In", "NotIn", "Exists". If empty, defaults to "In".
	Operator string `json:"operator,omitempty"`

	// Values sets the list of values to use for comparison. This is mutually exclusive with value.
	Values []string `json:"values,omitempty"`

	// Value sets the value to use for comparison. This is mutually exclusive with values.
	Value string `json:"value,omitempty"`
}

type Deploy struct {
	// KubeProxy configures a dedicated kube proxy.
	KubeProxy KubeProxy `json:"kubeProxy,omitempty"`

	// Metallb configures a dedicated metallb.
	Metallb Metallb `json:"metallb,omitempty"`

	// CNI configures a dedicated CNI.
	CNI CNI `json:"cni,omitempty"`

	// CSI configures a dedicated CSI.
	CSI CSI `json:"csi,omitempty"`

	// LocalPathProvisioner configures a dedicated local path provisioner.
	LocalPathProvisioner LocalPathProvisioner `json:"localPathProvisioner,omitempty"`

	// IngressNginx configures a dedicated ingress-nginx.
	//
	// Deprecated: We do not deploy ingress nginx and the project is being deprecated.
	IngressNginx IngressNginx `json:"ingressNginx,omitempty"`

	// MetricsServer configures a dedicated metrics server.
	MetricsServer DeployMetricsServer `json:"metricsServer,omitempty"`

	// VolumeSnapshotController configures a dedicated CSI snapshot-controller.
	//
	// Deprecated: Removed in 0.36.0. Setting this value is rejected by the Helm chart; remove it from your config.
	VolumeSnapshotController VolumeSnapshotController `json:"volumeSnapshotController,omitempty"`

	// ArgoCD configures dedicated argoCD Apps to deploy.
	ArgoCD vclusterconfig.ArgoCDDeploy `json:"argoCD,omitempty"`

	// Stacks configures dedicated stacks to deploy.
	Stacks []vclusterconfig.StackConfig `json:"stacks,omitempty"`
}

type CSI struct {
	// KubeVirt configures a dedicated kubevirt CSI.
	KubeVirt CSIKubeVirt `json:"kubeVirt,omitempty"`
}

type CSIKubeVirt struct {
	// Enabled enables kubevirt CSI. This allows workloads within this cluster to use
	// persistent volumes that vCluster provisions within its own namespace in the control plane cluster and hot plugs into
	// the kubevirt virtual machines that back the nodes of this cluster. The virtual machines have to run
	// within the same namespace as this cluster and vCluster annotates the nodes with the virtual machine
	// they run on, which the CSI node plugin needs. The volumes are provisioned as CDI data volumes, so CDI has to
	// be installed within the control plane cluster. This is only supported in private nodes mode.
	Enabled bool `json:"enabled,omitempty"`

	// Image sets the image for the kubevirt CSI node plugin. The controller side is part of the cluster's control
	// plane, so this is the only image that is deployed.
	Image string `json:"image,omitempty"`

	// ImagePullPolicy sets the policy for how to pull the image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// HostLabels sets additional labels vCluster adds to the persistent volume claims it creates within the
	// namespace of this cluster in the control plane cluster.
	HostLabels map[string]string `json:"hostLabels,omitempty"`

	// StorageClass configures the storage class that is created within this cluster.
	StorageClass CSIKubeVirtStorageClass `json:"storageClass,omitempty"`
}

type CSIKubeVirtStorageClass struct {
	// Enabled enables creating the storage class within this cluster.
	Enabled bool `json:"enabled,omitempty"`

	// Name sets the name of the storage class.
	Name string `json:"name,omitempty"`

	// Default determines whether the storage class should be the default storage class of this cluster. This is not
	// allowed while deploy.localPathProvisioner is enabled, because that creates a default storage class as well and
	// two default storage classes leave it to Kubernetes which provisioner a claim without a storage class ends up on.
	Default bool `json:"default,omitempty"`

	// HostStorageClassName sets the storage class within the control plane cluster that is used to provision the volumes.
	// If empty, the default storage class of the control plane cluster is used.
	HostStorageClassName string `json:"hostStorageClassName,omitempty"`

	// HostVolumeMode pins the volume mode of the volumes that are created within the control plane cluster. If empty, the
	// storage profile CDI keeps for the storage class of the control plane cluster decides.
	HostVolumeMode string `json:"hostVolumeMode,omitempty"`

	// Bus sets the bus the volumes are attached with to the virtual machine.
	Bus string `json:"bus,omitempty"`
}

type DeployMetricsServer struct {
	// Enabled enables metrics server.
	Enabled bool `json:"enabled,omitempty"`
}

// VolumeSnapshotController defines CSI volumes snapshot-controller configuration.
//
// Deprecated: Removed in 0.36.0. Setting this value is rejected by the Helm chart; remove it from your config.
type VolumeSnapshotController struct {
	// Enabled enables the CSI volumes snapshot-controller.
	Enabled bool `json:"enabled,omitempty"`
}

type IngressNginx struct {
	// Enabled enables ingress-nginx.
	Enabled bool `json:"enabled,omitempty"`

	// DefaultIngressClass determines whether the deployed ingress class should be the default ingress class.
	DefaultIngressClass bool `json:"defaultIngressClass,omitempty"`
}

type Metallb struct {
	// Enabled enables metallb.
	Enabled bool `json:"enabled,omitempty"`

	// ControllerImage sets the image for metallb controller.
	ControllerImage string `json:"controllerImage,omitempty"`

	// SpeakerImage sets the image for metallb speaker.
	SpeakerImage string `json:"speakerImage,omitempty"`

	// IPAddressPool configures the IP address pool to use for metallb.
	IPAddressPool MetallbIPAddressPool `json:"ipAddressPool,omitempty"`
}

type MetallbIPAddressPool struct {
	// Addresses sets a list of IP addresses to use for the IP address pool.
	Addresses []string `json:"addresses,omitempty"`

	// L2Advertisement enables L2 advertisement for the IP address pool.
	L2Advertisement bool `json:"l2Advertisement,omitempty"`
}

type Standalone struct {
	// Enabled enables standalone mode.
	Enabled bool `json:"enabled,omitempty"`

	// DataDir defines the data directory for the standalone mode.
	DataDir string `json:"dataDir,omitempty"`

	// AdvertiseAddress pins the IP address the standalone control plane advertises to the
	// kubernetes and konnectivity Services. Defaults to the VCLUSTER_STANDALONE_IP_ADDRESS env
	// var, then default-route interface detection. Set this on multi-homed hosts where the
	// default route is not reachable from the pod network.
	AdvertiseAddress string `json:"advertiseAddress,omitempty"`

	// AutoNodes deploys nodes automatically for standalone mode.
	AutoNodes StandaloneAutoNodes `json:"autoNodes,omitempty"`

	// JoinNode configures the standalone control plane node.
	JoinNode StandaloneJoinNode `json:"joinNode,omitempty"`
}

type StandaloneAutoNodes struct {
	// Provider sets the node provider of the nodes in this pool.
	Provider string `json:"provider,omitempty"`

	// Quantity sets the number of nodes to deploy for standalone mode.
	Quantity int `json:"quantity,omitempty"`

	// NodeTypeSelector filters the types of nodes that can be provisioned by this pool.
	// All requirements must be met for a node type to be eligible.
	NodeTypeSelector []Requirement `json:"nodeTypeSelector,omitempty"`
}

type StandaloneJoinNode struct {
	// Enabled determines whether the standalone node should be joined into the cluster. If false, only the control plane binaries will be executed and no node will show up in the actual cluster.
	Enabled bool `json:"enabled,omitempty"`

	JoinConfiguration `json:",inline"`
}

type JoinConfiguration struct {
	// PreInstallCommands sets commands that will be executed before containerd, kubelet etc. is installed.
	PreInstallCommands []string `json:"preInstallCommands,omitempty"`

	// PreJoinCommands sets commands that will be executed before kubeadm join is executed.
	PreJoinCommands []string `json:"preJoinCommands,omitempty"`

	// PostJoinCommands sets commands that will be executed after kubeadm join is executed.
	PostJoinCommands []string `json:"postJoinCommands,omitempty"`

	// Containerd configures the containerd join process.
	Containerd ContainerdJoin `json:"containerd,omitempty"`

	// CACertPath sets the path to the SSL certificate authority used to
	// secure communications between node and control-plane.
	// Defaults to "/etc/kubernetes/pki/ca.crt".
	CACertPath string `json:"caCertPath,omitempty"`

	// SkipPhases sets a list of phases to skip during command execution.
	// The list of phases can be obtained with the "kubeadm join --help" command.
	SkipPhases []string `json:"skipPhases,omitempty"`

	// NodeRegistration configures the node registration similar to the kubeadm node registration.
	NodeRegistration NodeRegistration `json:"nodeRegistration,omitempty"`
}

type ContainerdJoin struct {
	// Enabled determines whether containerd should be installed and configured by vCluster.
	Enabled bool `json:"enabled,omitempty"`

	// Registry configures how containerd uses registries.
	Registry ContainerdRegistry `json:"registry,omitempty"`

	// PauseImage sets the image for the pause container.
	PauseImage string `json:"pauseImage,omitempty"`
}

type ContainerdRegistry struct {
	// ConfigPath sets the path to the containerd registry config.
	ConfigPath string `json:"configPath,omitempty"`

	// Mirrors configures the containerd registry mirrors. E.g. myregistry.io:5000 or docker.io. See https://github.com/containerd/containerd/blob/main/docs/hosts.md for more details.
	Mirrors map[string]ContainerdMirror `json:"mirrors,omitempty"`

	// Auth configures the containerd registry auth. See https://github.com/containerd/containerd/blob/main/docs/cri/registry.md#configure-registry-credentials for more details.
	Auth map[string]ContainerdRegistryAuth `json:"auth,omitempty"`
}

type ContainerdRegistryAuth struct {
	// Username sets the username for the containerd registry.
	Username string `json:"username,omitempty"`

	// Password sets the password for the containerd registry.
	Password string `json:"password,omitempty"`

	// IdentityToken sets the token for the containerd registry.
	IdentityToken string `json:"identityToken,omitempty"`

	// Auth sets the auth config for the containerd registry.
	Auth string `json:"auth,omitempty"`
}

type ContainerdMirror struct {
	// Server sets the fallback server to use for the containerd registry mirror. E.g. https://registry-1.docker.io. See https://github.com/containerd/containerd/blob/main/docs/hosts.md for more details.
	Server string `json:"server,omitempty"`

	// CACert sets paths to CA certificates to use for the containerd registry mirror.
	CACert []string `json:"caCert,omitempty"`

	// SkipVerify skips the certificate verification for the containerd registry mirror and allows http connections.
	SkipVerify bool `json:"skipVerify,omitempty"`

	// Capabilities sets a list of capabilities to enable for the containerd registry mirror. If empty, will use pull and resolve capabilities.
	Capabilities []string `json:"capabilities,omitempty"`

	// OverridePath overrides the path for the containerd registry mirror.
	OverridePath bool `json:"overridePath,omitempty"`

	// Hosts configures the containerd registry mirror hosts. See https://github.com/containerd/containerd/blob/main/docs/hosts.md for more details.
	Hosts []ContainerdMirrorHost `json:"hosts,omitempty"`
}

type ContainerdMirrorHost struct {
	// Server sets the server to use for the containerd registry mirror host. E.g. http://192.168.31.250:5000.
	Server string `json:"server,omitempty"`

	// CACert sets paths to CA certificates to use for the containerd registry mirror host.
	CACert []string `json:"caCert,omitempty"`

	// SkipVerify skips the certificate verification for the containerd registry mirror and allows http connections.
	SkipVerify bool `json:"skipVerify,omitempty"`

	// Capabilities sets a list of capabilities to enable for the containerd registry mirror. If empty, will use pull and resolve capabilities.
	Capabilities []string `json:"capabilities,omitempty"`

	// OverridePath overrides the path for the containerd registry mirror.
	OverridePath bool `json:"overridePath,omitempty"`
}

type NodeRegistration struct {
	// CRISocket sets the socket for the CRI.
	CRISocket string `json:"criSocket,omitempty"`

	// KubeletExtraArgs passes through extra arguments to the kubelet. The arguments here are passed to the kubelet command line via the environment file
	// kubeadm writes at runtime for the kubelet to source. This overrides the generic base-level configuration in the kubelet-config ConfigMap
	// Flags have higher priority when parsing. These values are local and specific to the node kubeadm is executing on.
	// An argument name in this list is the flag name as it appears on the command line except without leading dash(es).
	// Extra arguments will override existing default arguments. Duplicate extra arguments are allowed.
	KubeletExtraArgs []KubeletExtraArg `json:"kubeletExtraArgs,omitempty"`

	// Taints sets additional taints for the kubelet.
	Taints []KubeletJoinTaint `json:"taints,omitempty"`

	// IgnorePreflightErrors provides a slice of pre-flight errors to be ignored when the current node is registered, e.g. 'IsPrivilegedUser,Swap'.
	// Value 'all' ignores errors from all checks.
	IgnorePreflightErrors []string `json:"ignorePreflightErrors,omitempty"`

	// ImagePullPolicy specifies the policy for image pulling during kubeadm "init" and "join" operations.
	// The value of this field must be one of "Always", "IfNotPresent" or "Never".
	// If this field is unset kubeadm will default it to "IfNotPresent", or pull the required images if not present on the host.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`
}

// KubeletExtraArg represents an argument with a name and a value.
type KubeletExtraArg struct {
	// Name sets the name of the argument.
	Name string `json:"name"`
	// Value sets the value of the argument.
	Value string `json:"value"`
}

type KubeletJoinTaint struct {
	// Key sets the taint key to be applied to a node. Required.
	Key string `json:"key"`
	// Value sets the taint value corresponding to the taint key.
	// +optional
	Value string `json:"value,omitempty"`
	// Effect sets the effect of the taint on pods
	// that do not tolerate the taint. Required.
	// Valid effects are NoSchedule, PreferNoSchedule and NoExecute.
	Effect string `json:"effect"`
}

type LocalPathProvisioner struct {
	// Enabled enables LocalPathProvisioner.
	Enabled bool `json:"enabled,omitempty"`

	// Image sets the image for local path provisioner.
	Image string `json:"image,omitempty"`

	// ImagePullPolicy sets the policy for how to pull the image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// NodePath sets the path on the node where to create the persistent volume directories.
	NodePath string `json:"nodePath,omitempty"`
}

type CNI struct {
	// Flannel configures dedicated Flannel settings.
	Flannel CNIFlannel `json:"flannel,omitempty"`
}

type CNIFlannel struct {
	// Enabled enables Flannel.
	Enabled bool `json:"enabled,omitempty"`

	// Image sets the image for Flannel main container.
	Image string `json:"image,omitempty"`

	// InitImage sets the image for Flannel init container.
	InitImage string `json:"initImage,omitempty"`

	// ImagePullPolicy sets the policy for how to pull the image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// Tolerations sets extra tolerations for the Flannel DaemonSet. They are added to the default toleration, which tolerates every NoSchedule taint.
	Tolerations []any `json:"tolerations,omitempty"`
}

type AutoUpgrade struct {
	// Enabled enables auto upgrade.
	Enabled bool `json:"enabled,omitempty"`

	// Image sets the image for the auto upgrade pod started by vCluster. If empty defaults to the controlPlane.statefulSet.image.
	Image string `json:"image,omitempty"`

	// ImagePullPolicy sets the policy for how to pull the image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// NodeSelector sets the node selector for the auto upgrade. If empty will select all worker nodes.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// BinariesPath sets the base path for the kubeadm binaries. Defaults to /usr/local/bin.
	BinariesPath string `json:"binariesPath,omitempty"`

	// CNIBinariesPath sets the base path for the CNI binaries. Defaults to /opt/cni/bin.
	CNIBinariesPath string `json:"cniBinariesPath,omitempty"`

	// Concurrency sets the number of nodes that can be upgraded at the same time.
	Concurrency int `json:"concurrency,omitempty"`

	// PodSecurityContext specifies security context options on the pod level for the upgrade pod.
	PodSecurityContext map[string]any `json:"podSecurityContext,omitempty"`

	// ContainerSecurityContext specifies security context options on the container level for the upgrade container.
	ContainerSecurityContext map[string]any `json:"containerSecurityContext,omitempty"`
}

type Kubelet struct {
	// Config sets the config for the kubelet that will be merged into the default kubelet config. More information can be found here:
	// https://kubernetes.io/docs/reference/config-api/kubelet-config.v1beta1/#kubelet-config-k8s-io-v1beta1-KubeletConfiguration
	Config map[string]any `json:"config,omitempty"`
}

type KubeProxy struct {
	// Enabled enables the kube proxy.
	Enabled bool `json:"enabled,omitempty"`

	// Image sets the image for the kube-proxy.
	Image string `json:"image,omitempty"`

	// ImagePullPolicy sets the policy for how to pull the image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// NodeSelector sets the node selector for the kube-proxy.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// PriorityClassName sets the priority class name for the kube-proxy.
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// Tolerations sets the tolerations for the kube-proxy.
	Tolerations []any `json:"tolerations,omitempty"`

	// ExtraEnv sets the extra environment variables for the kube-proxy.
	ExtraEnv []any `json:"extraEnv,omitempty"`

	// ExtraArgs sets additional arguments to pass to the kube-proxy.
	ExtraArgs []string `json:"extraArgs,omitempty"`

	// Config sets the config for the kube-proxy that will be merged into the default kube-proxy config. More information can be found here:
	// https://kubernetes.io/docs/reference/config-api/kube-proxy-config.v1alpha1/#kubeproxy-config-k8s-io-v1alpha1-KubeProxyConfiguration
	Config map[string]any `json:"config,omitempty"`
}

type Konnectivity struct {
	// Server configures the konnectivity server.
	Server KonnectivityServer `json:"server,omitempty"`

	// Agent configures the konnectivity agent.
	Agent KonnectivityAgent `json:"agent,omitempty"`
}

type KonnectivityServer struct {
	// Enabled enables the konnectivity server.
	Enabled bool `json:"enabled,omitempty"`

	// ExtraArgs sets additional arguments to pass to the konnectivity server.
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

// KonnectivityAgentKind is the workload kind the konnectivity agent runs as.
type KonnectivityAgentKind string

const (
	// KonnectivityAgentKindDeployment runs a fixed number of konnectivity agents.
	KonnectivityAgentKindDeployment KonnectivityAgentKind = "Deployment"
	// KonnectivityAgentKindDaemonSet runs one konnectivity agent on every node.
	KonnectivityAgentKindDaemonSet KonnectivityAgentKind = "DaemonSet"
)

type KonnectivityAgent struct {
	// Enabled enables the konnectivity agent.
	Enabled bool `json:"enabled,omitempty"`

	// Kind sets the workload kind the konnectivity agent runs as. Deployment runs the number of agents set in replicas, DaemonSet runs one agent on every node. Defaults to Deployment. A konnectivity-agent DaemonSet in kube-system that vCluster did not create is left alone and keeps the agent a Deployment. Delete it and restart the control plane to run the agent as a DaemonSet.
	Kind KonnectivityAgentKind `json:"kind,omitempty" jsonschema:"enum=Deployment,enum=DaemonSet"`

	// Replicas sets the number of replicas for the konnectivity agent. Only used when kind is Deployment.
	Replicas int `json:"replicas,omitempty"`

	// Image sets the image for the konnectivity agent.
	Image string `json:"image,omitempty"`

	// ImagePullPolicy sets the policy for how to pull the image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// NodeSelector sets the node selector for the konnectivity agent.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// PriorityClassName sets the priority class name for the konnectivity agent.
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// Tolerations sets the tolerations for the konnectivity agent. If empty, a Deployment tolerates CriticalAddonsOnly and a DaemonSet tolerates every taint.
	Tolerations []any `json:"tolerations,omitempty"`

	// ExtraEnv sets the extra environment variables for the konnectivity agent.
	ExtraEnv []any `json:"extraEnv,omitempty"`

	// ExtraArgs sets additional arguments to pass to the konnectivity agent.
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

// Integrations holds config for vCluster integrations with other operators or tools running on the control plane cluster.
type Integrations struct {
	// MetricsServer reuses the metrics server from the control plane cluster within the cluster.
	MetricsServer MetricsServer `json:"metricsServer,omitempty"`

	// KubeVirt reuses a host kubevirt and makes certain CRDs from it available inside the cluster.
	KubeVirt KubeVirt `json:"kubeVirt,omitempty"`

	// ExternalSecrets reuses a host external secret operator and makes certain CRDs from it available inside the cluster.
	// - ExternalSecrets will be synced from the cluster to the control plane cluster.
	// - SecretStores will be synced from the cluster to the control plane cluster and then bi-directionally.
	// - ClusterSecretStores will be synced from the control plane cluster to the cluster.
	ExternalSecrets ExternalSecrets `json:"externalSecrets,omitempty"`

	// CertManager reuses a host cert-manager and makes its CRDs from it available inside the cluster.
	// - Certificates and Issuers will be synced from the cluster to the control plane cluster.
	// - ClusterIssuers will be synced from the control plane cluster to the cluster.
	CertManager CertManager `json:"certManager,omitempty"`

	// Istio syncs DestinationRules, Gateways and VirtualServices from the cluster to the control plane cluster.
	//
	// Deprecated: The Istio integration is deprecated and will be removed in a future release.
	Istio Istio `json:"istio,omitempty"`

	// Netris helps configure netris networking for the cluster.
	Netris vclusterconfig.NetrisIntegration `json:"netris,omitempty"`

	// ArgoCD helps configure ArgoCD for the cluster.
	ArgoCD vclusterconfig.ArgoCDIntegration `json:"argoCD,omitempty"`

	// Observability configures delivery of the platform metrics-writer credential.
	Observability vclusterconfig.ObservabilityIntegration `json:"observability,omitempty"`
}

// CertManager reuses a host cert-manager and makes its CRDs from it available inside the cluster.
type CertManager struct {
	EnableSwitch

	// Sync configures advanced syncing of cert-manager resources.
	Sync CertManagerSync `json:"sync,omitempty"`
}

type CertManagerSync struct {
	// ToHost configures syncing of cert-manager Certificates and Issuers from the cluster to the control plane cluster.
	ToHost CertManagerSyncToHost `json:"toHost,omitempty"`

	// FromHost configures syncing of cert-manager ClusterIssuers from the control plane cluster to the cluster.
	FromHost CertManagerSyncFromHost `json:"fromHost,omitempty"`
}

type CertManagerSyncToHost struct {
	// Certificates configures whether certificates should get synced from the cluster to the control plane cluster.
	Certificates EnableSwitch `json:"certificates,omitempty"`

	// Issuers configures whether issuers should get synced from the cluster to the control plane cluster.
	Issuers EnableSwitch `json:"issuers,omitempty"`
}

type CertManagerSyncFromHost struct {
	// ClusterIssuers configures whether (and which) cluster issuers should get synced from the control plane cluster to the cluster.
	ClusterIssuers ClusterIssuersSyncConfig `json:"clusterIssuers,omitempty"`
}

type ClusterIssuersSyncConfig struct {
	EnableSwitch
	// Selector defines what cluster issuers should be imported.
	Selector LabelSelector `json:"selector,omitempty"`
}

type Istio struct {
	EnableSwitch
	// Sync configures syncing of Istio resources between the cluster and the control plane cluster.
	Sync IstioSync `json:"sync,omitempty"`
}

type IstioSync struct {
	// ToHost configures syncing of Istio DestinationRules, Gateways, and VirtualServices from the cluster to the control plane cluster.
	ToHost IstioSyncToHost `json:"toHost,omitempty"`
}

type IstioSyncToHost struct {
	// DestinationRules configures whether Istio DestinationRules should get synced from the cluster to the control plane cluster.
	DestinationRules EnableSwitch `json:"destinationRules,omitempty"`

	// Gateways configures whether Istio Gateways should get synced from the cluster to the control plane cluster.
	Gateways EnableSwitch `json:"gateways,omitempty"`

	// VirtualServices configures whether Istio VirtualServices should get synced from the cluster to the control plane cluster.
	VirtualServices EnableSwitch `json:"virtualServices,omitempty"`
}

// ExternalSecrets reuses a host external secret operator and makes certain CRDs from it available inside the cluster.
type ExternalSecrets struct {
	// Enabled enables the external secret integration.
	Enabled bool `json:"enabled,omitempty"`
	// Version defines the version of the external secrets operator to use. If empty, the storage version will be used.
	Version string `json:"version,omitempty"`
	// Webhook configures whether the host webhooks are reused.
	Webhook EnableSwitch `json:"webhook,omitempty"`
	// Sync defines the syncing behavior for the integration.
	Sync ExternalSecretsSync `json:"sync,omitempty"`
}

type ExternalSecretsSync struct {
	// ToHost defines what resources are synced from the cluster to the control plane cluster.
	ToHost ExternalSecretsSyncToHostConfig `json:"toHost,omitempty"`
	// FromHost defines what resources are synced from the control plane cluster to the cluster.
	FromHost ExternalSecretsSyncFromHostConfig `json:"fromHost,omitempty"`
}

type ExternalSecretsSyncToHostConfig struct {
	// ExternalSecrets configures a label selector so only matching ExternalSecrets get synced from the cluster to the control plane cluster.
	ExternalSecrets SelectorConfig `json:"externalSecrets,omitempty"`
	// Stores configures whether secret stores should get synced from the cluster to the control plane cluster and then bi-directionally.
	Stores EnableSwitchSelector `json:"stores,omitempty"`
}

type ExternalSecretsSyncFromHostConfig struct {
	// ClusterStores configures whether cluster secrets stores should get synced from the control plane cluster to the cluster.
	ClusterStores EnableSwitchSelector `json:"clusterStores,omitempty"`
}

type SelectorConfig struct {
	// Selector defines the label selector a resource must match to get synced.
	Selector StandardLabelSelector `json:"selector,omitempty"`
}

type EnableSwitchSelector struct {
	SelectorConfig
	EnableSwitch
}

type LabelSelector struct {
	// Labels defines what labels should be looked for.
	Labels map[string]string `json:"labels,omitempty"`
}

// KubeVirt reuses a host kubevirt and makes certain CRDs from it available inside the cluster.
type KubeVirt struct {
	// Enabled enables the integration.
	Enabled bool `json:"enabled,omitempty"`
	// APIService configures where to find the virt-api service. Defaults to virt-api/kubevirt.
	APIService APIService `json:"apiService,omitempty"`
	// Webhook configures whether the webhook is enabled within the cluster.
	Webhook EnableSwitch `json:"webhook,omitempty"`
	// Sync configures what resources to sync.
	Sync KubeVirtSync `json:"sync,omitempty"`
}

// KubeVirtSync are the crds that are supported by this integration.
type KubeVirtSync struct {
	// DataVolumes configures whether DataVolumes should get synced.
	DataVolumes EnableSwitch `json:"dataVolumes,omitempty"`
	// VirtualMachineInstanceMigrations configures whether VirtualMachineInstanceMigrations should get synced.
	VirtualMachineInstanceMigrations EnableSwitch `json:"virtualMachineInstanceMigrations,omitempty"`
	// VirtualMachineInstances configures whether VirtualMachineInstances should get synced.
	VirtualMachineInstances EnableSwitch `json:"virtualMachineInstances,omitempty"`
	// VirtualMachines configures whether VirtualMachines should get synced.
	VirtualMachines EnableSwitch `json:"virtualMachines,omitempty"`
	// VirtualMachineClones configures whether VirtualMachineClones should get synced.
	VirtualMachineClones EnableSwitch `json:"virtualMachineClones,omitempty"`
	// VirtualMachinePools configures whether VirtualMachinePools should get synced.
	VirtualMachinePools EnableSwitch `json:"virtualMachinePools,omitempty"`
}

// MetricsServer reuses the metrics server from the control plane cluster within the cluster.
type MetricsServer struct {
	// Enabled enables the metrics server integration.
	Enabled bool `json:"enabled,omitempty"`

	// APIService configures where to find the metrics-server service. Defaults to metrics-server/kube-system.
	APIService APIService `json:"apiService,omitempty"`

	// Nodes determines whether metrics-server nodes api should get proxied from the control plane cluster to the cluster.
	Nodes bool `json:"nodes,omitempty"`

	// Pods determines whether metrics-server pods api should get proxied from the control plane cluster to the cluster.
	Pods bool `json:"pods,omitempty"`
}

// APIService holds configuration related to the api server.
type APIService struct {
	// Service references the service for the API server.
	Service APIServiceService `json:"service,omitempty"`
}

// APIServiceService holds the service name and namespace of the host apiservice.
type APIServiceService struct {
	// Name sets the name of the host service of the apiservice.
	Name string `json:"name,omitempty"`

	// Namespace sets the namespace of the host service of the apiservice.
	Namespace string `json:"namespace,omitempty"`

	// Port sets the target port on the host service to connect to.
	Port int `json:"port,omitempty"`
}

func (c *Config) UnmarshalYAMLStrict(data []byte) error {
	return UnmarshalYAMLStrict(data, c)
}

// GetPlatform returns the platform configuration from the new top-level field.
func (c *Config) GetPlatformConfig() *vclusterconfig.Platform {
	if c.Platform != nil {
		return c.Platform
	}

	return &vclusterconfig.Platform{}
}

func (c *Config) SetPlatformConfig(platformConfig *PlatformConfig) error {
	c.Platform = platformConfig
	return nil
}

// BackingStoreType returns the backing store type of the cluster.
// If no backing store is enabled, it returns StoreTypeUnknown.
func (c *Config) BackingStoreType() StoreType {
	switch {
	case c.ControlPlane.BackingStore.Etcd.Embedded.Enabled:
		return StoreTypeEmbeddedEtcd
	case c.ControlPlane.BackingStore.Etcd.External.Enabled:
		return StoreTypeExternalEtcd
	case c.ControlPlane.BackingStore.Etcd.Deploy.Enabled:
		return StoreTypeDeployedEtcd
	case c.ControlPlane.BackingStore.Database.Embedded.Enabled:
		return StoreTypeEmbeddedDatabase
	case c.ControlPlane.BackingStore.Database.External.Enabled:
		return StoreTypeExternalDatabase
	default:
		return StoreTypeEmbeddedDatabase
	}
}

func (c *Config) EmbeddedDatabase() bool {
	return !c.ControlPlane.BackingStore.Database.External.Enabled && !c.ControlPlane.BackingStore.Etcd.Embedded.Enabled && !c.ControlPlane.BackingStore.Etcd.Deploy.Enabled && !c.ControlPlane.BackingStore.Etcd.External.Enabled
}

func (c *Config) IsDockerRegistryDaemonEnabled() bool {
	return c.Experimental.Docker.Enabled && c.Experimental.Docker.RegistryProxy.Enabled
}

func (c *Config) IsVirtualSchedulerEnabled() bool {
	return c.ControlPlane.Distro.K8S.Scheduler.Enabled || c.ControlPlane.Advanced.VirtualScheduler.Enabled
}

func (c *Config) IsConfiguredForSleepMode() bool {
	if c == nil {
		return false
	}

	return c.Sleep != nil
}

func (c *Config) IsConfiguredForAutoDeletion() bool {
	if c == nil || c.Deletion == nil {
		return false
	}

	return c.Deletion.Auto != nil
}

// ValidateChanges checks for disallowed config changes.
func ValidateChanges(oldCfg, newCfg *Config) error {
	if err := ValidateStoreChanges(newCfg.BackingStoreType(), oldCfg.BackingStoreType()); err != nil {
		return err
	}
	if err := ValidateNamespaceSyncChanges(oldCfg, newCfg); err != nil { //nolint:revive
		return err
	}
	if err := ValidateVPNChanges(oldCfg, newCfg); err != nil {
		return err
	}

	return nil
}

// ValidateStoreChanges checks whether migrating from one store to the other is allowed.
func ValidateStoreChanges(currentStoreType, previousStoreType StoreType) error {
	if currentStoreType == previousStoreType {
		return nil
	}

	switch currentStoreType {
	case StoreTypeDeployedEtcd:
		fallthrough
	case StoreTypeEmbeddedEtcd:
		// switching from external ETCD, deploy ETCD, or embedded (SQLite) to deployed or embedded ETCD is valid
		if previousStoreType == StoreTypeExternalEtcd || previousStoreType == StoreTypeDeployedEtcd || previousStoreType == StoreTypeEmbeddedDatabase {
			return nil
		}
	case StoreTypeExternalDatabase:
		// switching from embedded to external ETCD is allowed because of a bug that labeled store types as embedded but used
		// external info if provided when the external "enabled" flag was not used. Now, using the "enabled" flag is required or
		// SQLite is used. The exception to allow this switch is necessary so they can toggle the "enabled" flag if the cluster
		// was previously using external. Otherwise, after upgrade the cluster will start using a fresh SQLite database.
		if previousStoreType == StoreTypeEmbeddedDatabase {
			return nil
		}
	default:
	}
	return fmt.Errorf("seems like you were using %s as a store before and now have switched to %s,"+
		" please make sure to not switch between vCluster stores", previousStoreType, currentStoreType)
}

func ValidateNamespaceSyncChanges(oldCfg, newCfg *Config) error {
	oldNamespaceConf := oldCfg.Sync.ToHost.Namespaces
	newNamespaceConf := newCfg.Sync.ToHost.Namespaces

	if oldNamespaceConf.Enabled != newNamespaceConf.Enabled {
		return fmt.Errorf("sync.toHost.namespaces.enabled is not allowed to be changed")
	}

	if oldNamespaceConf.MappingsOnly != newNamespaceConf.MappingsOnly {
		return fmt.Errorf("sync.toHost.namespaces.mappingsOnly is not allowed to be changed")
	}

	if !reflect.DeepEqual(oldNamespaceConf.Mappings.ByName, newNamespaceConf.Mappings.ByName) {
		return fmt.Errorf("sync.toHost.namespaces.mappings.byName is not allowed to be changed")
	}

	if !reflect.DeepEqual(oldNamespaceConf.Patches, newNamespaceConf.Patches) {
		return fmt.Errorf("sync.toHost.namespaces.patches is not allowed to be changed")
	}

	return nil
}

func ValidateVPNChanges(oldCfg *Config, newCfg *Config) error {
	if oldCfg.PrivateNodes.VPN.Enabled != newCfg.PrivateNodes.VPN.Enabled {
		return fmt.Errorf("privateNodes.vpn.enabled is not allowed to be changed")
	}

	if oldCfg.PrivateNodes.VPN.NodeToNode.Enabled != newCfg.PrivateNodes.VPN.NodeToNode.Enabled {
		return fmt.Errorf("privateNodes.vpn.nodeToNode.enabled is not allowed to be changed")
	}

	return nil
}

func (c *Config) IsProFeatureEnabled() bool {
	if os.Getenv("SKIP_VALIDATE_PRO_FEATURES") == "true" {
		return false
	}

	if len(c.Networking.ResolveDNS) > 0 {
		return true
	}

	if c.ControlPlane.CoreDNS.Embedded {
		return true
	}

	if c.ControlPlane.BackingStore.Database.External.Enabled {
		return true
	}

	if c.ControlPlane.BackingStore.Etcd.Embedded.Enabled {
		return true
	}

	if len(c.Policies.CentralAdmission.ValidatingWebhooks) > 0 || len(c.Policies.CentralAdmission.MutatingWebhooks) > 0 {
		return true
	}

	if c.ControlPlane.HostPathMapper.Central {
		return true
	}

	if len(c.Experimental.DenyProxyRequests) > 0 {
		return true
	}

	if len(c.Sync.ToHost.CustomResources) > 0 || len(c.Sync.FromHost.CustomResources) > 0 {
		return true
	}

	if c.Sync.ToHost.Namespaces.Enabled {
		return true
	}

	if c.Sync.ToHost.Pods.HybridScheduling.Enabled {
		return true
	}

	// private nodes is allowed in standalone mode
	if c.PrivateNodes.Enabled && !c.ControlPlane.Standalone.Enabled {
		return true
	}

	if c.Sync.ToHost.ResourceClaimTemplates.Enabled {
		return true
	}

	if c.Sync.ToHost.ResourceClaims.Enabled {
		return true
	}

	if c.Sync.FromHost.DeviceClasses.Enabled {
		return true
	}

	if c.Sleep != nil {
		return true
	}

	if c.Snapshots != nil {
		return true
	}

	if c.Deletion != nil {
		return true
	}

	if c.Platform != nil {
		return true
	}

	return false
}

func UnmarshalYAMLStrict(data []byte, i any) error {
	if err := yaml.UnmarshalStrict(data, i); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return nil
}

// ExportKubeConfig describes how vCluster should export the cluster's kubeconfig.
type ExportKubeConfig struct {
	ExportKubeConfigProperties

	// Secret declares in which control plane cluster secret vCluster should store the generated cluster kubeconfig.
	// If this is not defined, vCluster will create it with `vc-NAME`. If you specify another name,
	// vCluster creates the config in this other secret.
	//
	// Deprecated: Use AdditionalSecrets instead.
	Secret ExportKubeConfigSecretReference `json:"secret,omitempty"`

	// AdditionalSecrets specifies the additional control plane cluster secrets in which vCluster will store the
	// generated cluster kubeconfigs.
	AdditionalSecrets []ExportKubeConfigAdditionalSecretReference `json:"additionalSecrets,omitempty"`
}

// GetAdditionalSecrets returns optional additional kubeconfig Secrets.
//
// If the deprecated Secret property is set, GetAdditionalSecrets only returns that secret, and
// AdditionalSecrets is ignored. On the other hand, if the AdditionalSecrets property is set,
// GetAdditionalSecrets returns the secrets config from the AdditionalSecrets, and Secret property
// is ignored.
func (e *ExportKubeConfig) GetAdditionalSecrets() []ExportKubeConfigAdditionalSecretReference {
	if e.Secret.IsSet() {
		return []ExportKubeConfigAdditionalSecretReference{
			{
				ExportKubeConfigProperties: e.ExportKubeConfigProperties,
				Namespace:                  e.Secret.Namespace,
				Name:                       e.Secret.Name,
			},
		}
	}

	return e.AdditionalSecrets
}

type ExportKubeConfigProperties struct {
	// Context sets the name of the context within the generated kubeconfig to use.
	Context string `json:"context,omitempty"`

	// Server overrides the default https://localhost:8443 and specifies a custom hostname for the generated kubeconfig.
	Server string `json:"server,omitempty"`

	// Insecure determines whether tls should get skipped for the server.
	Insecure bool `json:"insecure,omitempty"`

	// ServiceAccount configures the exported kubeconfig to use a service account token instead of the default certificates.
	ServiceAccount ExportKubeConfigServiceAccount `json:"serviceAccount,omitempty"`
}

type ExportKubeConfigServiceAccount struct {
	// Name sets the name of the service account to be used to generate a service account token instead of the default certificates.
	Name string `json:"name,omitempty"`

	// Namespace sets the namespace of the service account to be used to generate a service account token instead of the default certificates.
	// If omitted, will use the kube-system namespace.
	Namespace string `json:"namespace,omitempty"`

	// ClusterRole sets the ClusterRole to assign to the service account.
	ClusterRole string `json:"clusterRole,omitempty"`
}

// Declare in which control plane cluster secret vCluster should store the generated cluster kubeconfig.
// If this is not defined, vCluster creates it with `vc-NAME`. If you specify another name,
// vCluster creates the config in this other secret.
type ExportKubeConfigSecretReference struct {
	// Name sets the name of the secret where the kubeconfig should get stored.
	Name string `json:"name,omitempty"`

	// Namespace sets the namespace where vCluster should store the kubeconfig secret. If this is not equal to the namespace
	// where you deployed vCluster, you need to make sure vCluster has access to this other namespace.
	Namespace string `json:"namespace,omitempty"`
}

// IsSet checks if at least one ExportKubeConfigSecretReference property is set.
func (s *ExportKubeConfigSecretReference) IsSet() bool {
	return *s != (ExportKubeConfigSecretReference{})
}

// ExportKubeConfigAdditionalSecretReference defines the additional control plane cluster secret in which
// vCluster stores the generated cluster kubeconfigs.
type ExportKubeConfigAdditionalSecretReference struct {
	ExportKubeConfigProperties

	// Name sets the name of the secret where the kubeconfig is stored.
	Name string `json:"name,omitempty"`

	// Namespace sets the namespace where vCluster stores the kubeconfig secret. If this is not equal to the namespace
	// where you deployed vCluster, you need to make sure vCluster has access to this other namespace.
	Namespace string `json:"namespace,omitempty"`
}

type Sync struct {
	// ToHost configures resources to sync from the cluster to the control plane cluster.
	ToHost SyncToHost `json:"toHost,omitempty"`

	// FromHost configures what resources vCluster should sync from the control plane cluster to the cluster.
	FromHost SyncFromHost `json:"fromHost,omitempty"`
}

type SyncToHost struct {
	// Pods configures whether pods created within the cluster should get synced to the control plane cluster.
	Pods SyncPods `json:"pods,omitempty"`

	// Secrets configures whether secrets created within the cluster should get synced to the control plane cluster.
	Secrets SyncAllResource `json:"secrets,omitempty"`

	// ConfigMaps configures whether config maps created within the cluster should get synced to the control plane cluster.
	ConfigMaps SyncAllResource `json:"configMaps,omitempty"`

	// Ingresses configures whether ingresses created within the cluster should get synced to the control plane cluster.
	Ingresses EnableSwitchWithPatches `json:"ingresses,omitempty"`

	// GatewayAPI defines Gateway API resources created within the cluster that should get synced to the control plane cluster.
	// Setting enabled: true turns on Gateway and HTTPRoute sync, imports control plane cluster GatewayClasses so Gateways in the cluster can resolve them, and serves the cluster's ReferenceGrants for validation; TLSRoutes and BackendTLSPolicies must be enabled individually.
	GatewayAPI GatewayAPIEnableSwitchWithPatches `json:"gatewayApi,omitempty"`

	// Services configures whether services created within the cluster should get synced to the control plane cluster.
	Services EnableSwitchWithPatches `json:"services,omitempty"`

	// Endpoints configures whether endpoints created within the cluster should get synced to the control plane cluster.
	Endpoints EnableSwitchWithPatches `json:"endpoints,omitempty"`

	// EndpointSlices configures whether endpointslices created within the cluster should get synced to the control plane cluster.
	EndpointSlices EnableSwitchWithPatches `json:"endpointSlices,omitempty"`

	// NetworkPolicies configures whether network policies created within the cluster should get synced to the control plane cluster.
	NetworkPolicies EnableSwitchWithPatches `json:"networkPolicies,omitempty"`

	// PersistentVolumeClaims configures whether persistent volume claims created within the cluster should get synced to the control plane cluster.
	PersistentVolumeClaims EnableSwitchWithPatches `json:"persistentVolumeClaims,omitempty"`

	// PersistentVolumes configures whether persistent volumes created within the cluster should get synced to the control plane cluster.
	PersistentVolumes EnableSwitchWithPatches `json:"persistentVolumes,omitempty"`

	// VolumeSnapshots configures whether volume snapshots created within the cluster should get synced to the control plane cluster.
	VolumeSnapshots EnableSwitchWithPatches `json:"volumeSnapshots,omitempty"`

	// VolumeSnapshotContents configures whether volume snapshot contents created within the cluster should get synced to the control plane cluster.
	VolumeSnapshotContents EnableSwitchWithPatches `json:"volumeSnapshotContents,omitempty"`

	// StorageClasses configures whether storage classes created within the cluster should get synced to the control plane cluster.
	StorageClasses EnableSwitchWithPatches `json:"storageClasses,omitempty"`

	// ServiceAccounts configures whether service accounts created within the cluster should get synced to the control plane cluster.
	ServiceAccounts EnableSwitchWithPatches `json:"serviceAccounts,omitempty"`

	// PodDisruptionBudgets configures whether pod disruption budgets created within the cluster should get synced to the control plane cluster.
	PodDisruptionBudgets EnableSwitchWithPatches `json:"podDisruptionBudgets,omitempty"`

	// PriorityClasses configures whether priority classes created within the cluster should get synced to the control plane cluster.
	PriorityClasses EnableSwitchWithPatches `json:"priorityClasses,omitempty"`

	// CustomResources defines what custom resources should get synced from the cluster to the control plane cluster. vCluster will copy the definition automatically from control plane cluster to cluster on startup.
	// vCluster will also automatically add any required RBAC permissions to the vCluster role for this to work.
	CustomResources map[string]SyncToHostCustomResource `json:"customResources,omitempty"`

	// Namespaces configures whether namespaces created within the cluster should get synced to the control plane cluster.
	Namespaces SyncToHostNamespaces `json:"namespaces,omitempty"`

	// ResourceClaims configures whether resource claims created within the cluster should get synced to the control plane cluster.
	ResourceClaims EnableSwitchWithPatches `json:"resourceClaims,omitempty"`

	// ResourceClaimTemplates configures whether resourceClaimTemplates created within the cluster should get synced to the control plane cluster.
	ResourceClaimTemplates EnableSwitchWithPatches `json:"resourceClaimTemplates,omitempty"`
}

type EnableSwitchWithPatches struct {
	// Enabled enables this option.
	Enabled bool `json:"enabled,omitempty"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`
}

type GatewayAPIEnableSwitchWithPatches struct {
	EnableSwitchWithPatches

	// HTTPRoutes configures HTTPRoute sync to the control plane cluster.
	HTTPRoutes EnableSwitchWithPatches `json:"httpRoutes,omitempty"`

	// Gateways configures sync of Gateways created in the cluster to the control plane cluster.
	Gateways EnableSwitchWithPatches `json:"gateways,omitempty"`

	// TLSRoutes configures TLSRoute sync to the control plane cluster.
	TLSRoutes EnableSwitchWithPatches `json:"tlsRoutes,omitempty"`

	// BackendTLSPolicies configures BackendTLSPolicy sync to the control plane cluster.
	BackendTLSPolicies EnableSwitchWithPatches `json:"backendTLSPolicies,omitempty"`

	// ReferenceGrants configures ReferenceGrant sync to the control plane cluster. Enabled may be "auto", "true", or "false".
	// In auto mode grants follow route sync and are validated within the cluster; they sync to the control plane cluster only when namespace sync is also enabled.
	ReferenceGrants EnableAutoSwitchWithPatches `json:"referenceGrants,omitempty"`
}

type EnableSwitchWithResourcesMappings struct {
	// Enabled enables this option.
	Enabled bool `json:"enabled,omitempty"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`

	// Mappings defines mappings for Namespace and Object.
	Mappings FromHostMappings `json:"mappings,omitempty"`
}

type FromHostMappings struct {
	// ByName defines a map of control-plane-object-namespace/control-plane-object-name: cluster-object-namespace/cluster-object-name.
	// There are several wildcards supported:
	// 1. To match all objects in a control plane namespace and sync them to a different namespace in the cluster:
	// byName:
	//   "foo/*": "foo-in-virtual/*"
	// 2. To match a specific object in the control plane namespace and sync it to the same namespace with the same name:
	// byName:
	//   "foo/my-object": "foo/my-object"
	// 3. To match a specific object in the control plane namespace and sync it to the same namespace with a different name:
	// byName:
	//   "foo/my-object": "foo/my-virtual-object"
	// 4. To match all objects in the vCluster namespace and sync them to a different namespace in the cluster:
	// byName:
	//   "": "my-virtual-namespace/*"
	// 5. To match specific objects in the vCluster namespace and sync them to a different namespace in the cluster:
	// byName:
	//   "/my-object": "my-virtual-namespace/my-object"
	ByName map[string]string `json:"byName,omitempty"`
}

type SyncFromHost struct {
	// Nodes configures whether nodes should get synced from the control plane cluster to the cluster, but not back.
	Nodes SyncNodes `json:"nodes,omitempty"`

	// Events configures whether events should get synced from the control plane cluster to the cluster, but not back.
	Events EnableSwitchWithPatches `json:"events,omitempty"`

	// IngressClasses configures whether ingress classes should get synced from the control plane cluster to the cluster, but not back.
	IngressClasses EnableSwitchWithPatchesAndSelector `json:"ingressClasses,omitempty"`

	// GatewayClasses configures whether gateway classes should get synced from the control plane cluster to the cluster, but not back.
	GatewayClasses EnableSwitchWithPatchesAndSelector `json:"gatewayClasses,omitempty"`

	// Gateways configures whether selected control plane Gateways should get synced from the control plane cluster to the cluster, but not back.
	Gateways FromHostGateways `json:"gateways,omitempty"`

	// RuntimeClasses configures whether runtime classes should get synced from the control plane cluster to the cluster, but not back.
	RuntimeClasses EnableSwitchWithPatchesAndSelector `json:"runtimeClasses,omitempty"`

	// PriorityClasses configures whether priority classes should get synced from the control plane cluster to the cluster, but not back.
	PriorityClasses EnableSwitchWithPatchesAndSelector `json:"priorityClasses,omitempty"`

	// StorageClasses configures whether storage classes should get synced from the control plane cluster to the cluster, but not back. If auto, is automatically enabled when the virtual scheduler is enabled.
	StorageClasses EnableAutoSwitchWithPatchesAndSelector `json:"storageClasses,omitempty"`

	// CSINodes configures whether csi nodes should get synced from the control plane cluster to the cluster, but not back. If auto, is automatically enabled when the virtual scheduler is enabled.
	CSINodes EnableAutoSwitchWithPatches `json:"csiNodes,omitempty"`

	// CSIDrivers configures whether csi drivers should get synced from the control plane cluster to the cluster, but not back. If auto, is automatically enabled when the virtual scheduler is enabled.
	CSIDrivers EnableAutoSwitchWithPatches `json:"csiDrivers,omitempty"`

	// CSIStorageCapacities configures whether csi storage capacities should get synced from the control plane cluster to the cluster, but not back. If auto, is automatically enabled when the virtual scheduler is enabled.
	CSIStorageCapacities EnableAutoSwitchWithPatches `json:"csiStorageCapacities,omitempty"`

	// CustomResources defines what custom resources should get synced read-only to the cluster from the control plane cluster. vCluster will automatically add any required RBAC to vCluster's ClusterRole.
	CustomResources map[string]SyncFromHostCustomResource `json:"customResources,omitempty"`

	// VolumeSnapshotClasses configures whether volume snapshot classes get synced from the control plane cluster to the cluster.
	VolumeSnapshotClasses EnableSwitchWithPatches `json:"volumeSnapshotClasses,omitempty"`

	// ConfigMaps configures whether config maps in the control plane cluster should get synced to the cluster.
	ConfigMaps EnableSwitchWithResourcesMappings `json:"configMaps,omitempty"`

	// Secrets configures whether secrets in the control plane cluster should get synced to the cluster.
	Secrets EnableSwitchWithResourcesMappings `json:"secrets,omitempty"`

	// DeviceClasses configures whether device classes in the control plane cluster should get synced to the cluster.
	DeviceClasses EnableSwitchWithPatchesAndSelector `json:"deviceClasses,omitempty"`
}

type StandardLabelSelector v1.LabelSelector

func (s StandardLabelSelector) Empty() bool {
	selector, err := s.ToSelector()
	return err == nil && selector.Empty()
}

func (s StandardLabelSelector) Matches(obj client.Object) (bool, error) {
	selector, err := s.ToSelector()
	if err != nil {
		return false, fmt.Errorf("failed to convert label selector: %w", err)
	}
	return selector.Matches(labels.Set(obj.GetLabels())), nil
}

func (s StandardLabelSelector) ToSelector() (labels.Selector, error) {
	ls := v1.LabelSelector(s)
	return v1.LabelSelectorAsSelector(&ls)
}

type EnableSwitchWithPatchesAndSelector struct {
	EnableSwitchWithPatches

	// Selector defines the selector to use for the resource. If not set, all resources of that type will be synced.
	Selector StandardLabelSelector `json:"selector,omitempty"`
}

type FromHostGateways struct {
	EnableSwitchWithPatchesAndSelector

	// Mappings defines control plane Gateway namespace/name to cluster namespace/name placement.
	Mappings FromHostMappings `json:"mappings,omitempty"`

	// AllowedRoutes configures the allowedRoutes policy shown in the cluster on imported Gateways and enforced for Routes.
	AllowedRoutes GatewayAllowedRoutesConfig `json:"allowedRoutes,omitempty"`

	// Status configures how Gateway status is mirrored.
	Status GatewayImportStatus `json:"status,omitempty"`

	// Metadata configures imported Gateway metadata visibility.
	Metadata GatewayImportMetadata `json:"metadata,omitempty"`

	// Sanitize configures sensitive control plane field sanitization.
	Sanitize GatewayImportSanitize `json:"sanitize,omitempty"`
}

type GatewayAllowedRoutesConfig struct {
	// DefaultVirtualNamespacePolicy sets the allowedRoutes namespace policy applied to every listener of imported Gateways that have no matching override.
	// If GatewayVirtualNamespacePolicy.From is empty (the default), the imported listeners' allowedRoutes are cleared, so only routes in the imported Gateway's own namespace can attach.
	DefaultVirtualNamespacePolicy *GatewayVirtualNamespacePolicy `json:"defaultVirtualNamespacePolicy,omitempty"`

	// Overrides lists per-Gateway overrides of the allowedRoutes policy and allowed hostnames, matched by control plane Gateway namespace and name.
	Overrides []GatewayAllowedRoutesPolicyOverride `json:"overrides,omitempty"`
}

type GatewayAllowedRoutesPolicyOverride struct {
	// HostNamespace sets the namespace of the control plane Gateway this override applies to. The Gateway must be covered by mappings.byName.
	HostNamespace string `json:"hostNamespace,omitempty"`

	// Name sets the name of the control plane Gateway this override applies to.
	Name string `json:"name,omitempty"`

	// VirtualNamespacePolicy sets the allowedRoutes namespace policy for this Gateway's listeners, replacing defaultVirtualNamespacePolicy.
	// If from is empty, the default policy applies.
	VirtualNamespacePolicy GatewayVirtualNamespacePolicy `json:"virtualNamespacePolicy,omitempty"`

	// AllowedHostnames lists the hostnames that HTTPRoutes and TLSRoutes attached to this Gateway may use, either exact or with a leading "*." wildcard.
	// If set, routes without hostnames are rejected.
	AllowedHostnames []string `json:"allowedHostnames,omitempty"`
}

type GatewayVirtualNamespacePolicy struct {
	// From sets which namespaces in the cluster may attach routes to the imported Gateway. Allowed values are "All", "Same", and "Selector".
	From string `json:"from,omitempty"`

	// Selector sets the label selector for namespaces that may attach routes when from is "Selector". Required when from is "Selector".
	Selector StandardLabelSelector `json:"selector,omitempty"`
}

type GatewayImportStatus struct {
	// ExposeAddresses determines whether the control plane Gateway's status addresses are copied to the imported Gateway. Defaults to false.
	ExposeAddresses bool `json:"exposeAddresses,omitempty"`
}

type GatewayImportMetadata struct {
	// ExposeSourceGateway determines whether the imported Gateway gets the vcluster.loft.sh/source-gateway annotation with the control plane Gateway's namespace and name. Defaults to false.
	ExposeSourceGateway bool `json:"exposeSourceGateway,omitempty"`
}

type GatewayImportSanitize struct {
	// CertificateRefs determines whether listener TLS certificateRefs are removed from the imported Gateway. Defaults to true.
	CertificateRefs bool `json:"certificateRefs,omitempty"`

	// Infrastructure determines whether spec.infrastructure is removed from the imported Gateway. Defaults to true.
	Infrastructure bool `json:"infrastructure,omitempty"`
}

type EnableAutoSwitchWithPatchesAndSelector struct {
	EnableAutoSwitchWithPatches

	// Selector defines the selector to use for the resource. If not set, all resources of that type will be synced.
	Selector StandardLabelSelector `json:"selector,omitempty"`
}

// SyncToHostNamespaces defines how namespaces should be synced from the cluster to the control plane cluster.
type SyncToHostNamespaces struct {
	// Enabled enables this option.
	Enabled bool `json:"enabled,omitempty" jsonschema:"required"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`

	// Mappings defines mappings for Namespace and Object.
	Mappings FromHostMappings `json:"mappings,omitempty"`

	// MappingsOnly determines whether requests are restricted to namespaces matched by mappings. Creating or operating in any other namespace, except default, is rejected.
	MappingsOnly bool `json:"mappingsOnly,omitempty"`

	// ExtraLabels sets additional labels to add to the namespace in the control plane cluster.
	ExtraLabels map[string]string `json:"extraLabels,omitempty"`
}

type SyncToHostCustomResource struct {
	// Enabled enables this option.
	Enabled bool `json:"enabled,omitempty" jsonschema:"required"`

	// Scope defines the scope of the resource. If undefined, will use Namespaced. Currently only Namespaced is supported.
	Scope Scope `json:"scope,omitempty"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`
}

type Scope string

const (
	ScopeNamespaced Scope = "Namespaced"
	ScopeCluster    Scope = "Cluster"
)

type TranslatePatch struct {
	// Path sets the path within the patch to target. If the path is not found within the patch, the patch is not applied.
	Path string `json:"path,omitempty" jsonschema:"required"`

	// Expression transforms the value with the given JavaScript expression when syncing from the cluster to the control plane cluster.
	// For built-in fromHost resources other than configMaps, secrets and customResources, it applies from the control plane cluster to the cluster instead.
	Expression string `json:"expression,omitempty"`

	// ReverseExpression transforms the value with the given JavaScript expression when syncing from the control plane cluster to the cluster.
	// For built-in fromHost resources other than configMaps, secrets and customResources, it applies from the cluster to the control plane cluster instead.
	ReverseExpression string `json:"reverseExpression,omitempty"`

	// Reference treats the path value as a reference to another object and will rewrite it based on the chosen mode
	// automatically. In single-namespace mode this will translate the name to "vxxxxxxxxx" to avoid conflicts with
	// other names, in multi-namespace mode this will not translate the name.
	Reference *TranslatePatchReference `json:"reference,omitempty"`

	// Labels treats the path value as a labels selector.
	Labels *TranslatePatchLabels `json:"labels,omitempty"`
}

type TranslatePatchLabels struct{}

type TranslatePatchReference struct {
	// APIVersion sets the apiVersion of the referenced object.
	APIVersion string `json:"apiVersion,omitempty" jsonschema:"required"`

	// APIVersionPath sets the optional relative path used to determine the apiVersion. If APIVersionPath is not found, will fallback to apiVersion.
	APIVersionPath string `json:"apiVersionPath,omitempty"`

	// Kind sets the kind of the referenced object.
	Kind string `json:"kind,omitempty" jsonschema:"required"`

	// KindPath sets the optional relative path to use to determine the kind. If KindPath is not found, will fallback to kind.
	KindPath string `json:"kindPath,omitempty"`

	// NamePath sets the optional relative path to the reference name within the object.
	NamePath string `json:"namePath,omitempty"`

	// NamespacePath sets the optional relative path to the reference namespace within the object. If omitted or not found, namespacePath equals to the
	// metadata.namespace path of the object.
	NamespacePath string `json:"namespacePath,omitempty"`
}

type SyncFromHostCustomResource struct {
	// Enabled enables this option.
	Enabled bool `json:"enabled,omitempty" jsonschema:"required"`

	// Scope defines the scope of the resource.
	Scope Scope `json:"scope,omitempty" jsonschema:"required"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`

	// Mappings defines mappings for Namespace and Object.
	Mappings FromHostMappings `json:"mappings,omitempty"`
}

type EnableAutoSwitch struct {
	// Enabled enables this option.
	Enabled StrBool `json:"enabled,omitempty" jsonschema:"oneof_type=string;boolean"`
}

type EnableAutoSwitchWithPatches struct {
	// Enabled enables this option.
	Enabled StrBool `json:"enabled,omitempty" jsonschema:"oneof_type=string;boolean"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`
}

type EnableSwitch struct {
	// Enabled enables this option.
	Enabled bool `json:"enabled,omitempty"`
}

type SyncAllResource struct {
	// Enabled enables this option.
	Enabled bool `json:"enabled,omitempty"`

	// All determines whether all resources of that type should get synced or only the necessary ones that are needed.
	All bool `json:"all,omitempty"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`
}

type SyncPods struct {
	// Enabled enables pod syncing.
	Enabled bool `json:"enabled,omitempty"`

	// TranslateImage maps an image to another image that should be used instead. For example this can be used to rewrite
	// a certain image that is used within the cluster to be another image on the control plane cluster.
	TranslateImage map[string]string `json:"translateImage,omitempty"`

	// EnforceTolerations adds the specified tolerations to all pods synced by the cluster.
	EnforceTolerations []string `json:"enforceTolerations,omitempty"`

	// UseSecretsForSATokens uses secrets to save the generated service account tokens by cluster instead of using a
	// pod annotation.
	UseSecretsForSATokens bool `json:"useSecretsForSATokens,omitempty"`

	// RuntimeClassName sets the runtime class for synced pods.
	RuntimeClassName string `json:"runtimeClassName,omitempty"`

	// PriorityClassName sets the priority class for synced pods.
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// RewriteHosts configures a special option needed to rewrite statefulset containers to allow the correct FQDN. cluster will add
	// a small container to each stateful set pod that will initially rewrite the /etc/hosts file to match the FQDN expected by
	// the cluster.
	RewriteHosts SyncRewriteHosts `json:"rewriteHosts,omitempty"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`

	// HybridScheduling enables and configures hybrid scheduling for pods in the cluster.
	HybridScheduling HybridScheduling `json:"hybridScheduling,omitempty"`
}

type SyncRewriteHosts struct {
	// Enabled enables rewriting stateful set pods.
	Enabled bool `json:"enabled,omitempty"`

	// InitContainer configures extra options for the init container used by vCluster to rewrite the FQDN for stateful set pods.
	InitContainer SyncRewriteHostsInitContainer `json:"initContainer,omitempty"`
}

type SyncRewriteHostsInitContainer struct {
	// Image sets the image cluster should use to rewrite this FQDN.
	Image Image `json:"image,omitempty"`

	// Resources sets the resources that should be assigned to the init container for each stateful set init container.
	Resources Resources `json:"resources,omitempty"`
}

type HybridScheduling struct {
	// Enabled enables hybrid scheduling.
	Enabled bool `json:"enabled,omitempty"`

	// HostSchedulers lists the schedulers that are deployed on the control plane cluster.
	HostSchedulers []string `json:"hostSchedulers,omitempty"`
}

type SyncNodes struct {
	// Enabled enables syncing real nodes. If this is disabled, vCluster will create fake nodes instead.
	Enabled bool `json:"enabled,omitempty"`

	// SyncBackChanges enables syncing labels and taints from the cluster to the control plane cluster. If this is enabled someone within the cluster will be able to change the labels and taints of the control plane cluster node.
	SyncBackChanges bool `json:"syncBackChanges,omitempty"`

	// ClearImageStatus erases the image status when syncing a node. This allows to hide images that are pulled by the node.
	ClearImageStatus bool `json:"clearImageStatus,omitempty"`

	// Selector defines more granularly which nodes should get synced from the control plane cluster to the cluster.
	Selector SyncNodeSelector `json:"selector,omitempty"`

	// Patches applies patches to the resource according to the provided specification.
	Patches []TranslatePatch `json:"patches,omitempty"`
}

type SyncNodeSelector struct {
	// All determines whether all nodes should get synced by vCluster from the control plane cluster to the cluster or only the ones where pods are assigned to.
	All bool `json:"all,omitempty"`

	// Labels sets the node labels used to sync nodes from control plane cluster to cluster. This will also set the node selector when syncing a pod from cluster to control plane cluster to the same value.
	Labels map[string]string `json:"labels,omitempty"`
}

type ServiceMonitor struct {
	// Enabled configures if vCluster should create the service monitor at runtime after publishing a scoped metrics token.
	Enabled bool `json:"enabled,omitempty"`

	// Labels sets the extra labels to add to the service monitor.
	Labels map[string]string `json:"labels,omitempty"`

	// Annotations sets the extra annotations to add to the service monitor.
	Annotations map[string]string `json:"annotations,omitempty"`

	// Interval sets the scrape interval used for every endpoint in the service monitor, e.g. "60s". Defaults to "30s".
	Interval string `json:"interval,omitempty"`
}

type Networking struct {
	// ServiceCIDR sets the service CIDR for the cluster when privateNodes.enabled is true. Defaults to 10.96.0.0/12.
	ServiceCIDR string `json:"serviceCIDR,omitempty"`

	// PodCIDR sets the pod cidr for the cluster. This should only be set if privateNodes.enabled is true.
	PodCIDR string `json:"podCIDR,omitempty"`

	// ReplicateServices allows replicating services from the control plane cluster within the cluster or the other way around.
	ReplicateServices ReplicateServices `json:"replicateServices,omitempty"`

	// ResolveDNS allows defining extra DNS rules. This only works if embedded coredns is configured.
	ResolveDNS []ResolveDNS `json:"resolveDNS,omitempty" product:"pro"`

	// Advanced configures advanced network options.
	Advanced NetworkingAdvanced `json:"advanced,omitempty"`
}

func (n Networking) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(n))
}

type ReplicateServices struct {
	// ToHost defines the services that should get synced from cluster to the control plane cluster. If services are
	// synced to a different namespace than the cluster is in, additional permissions for the other namespace
	// are required.
	ToHost []ServiceMapping `json:"toHost,omitempty"`

	// FromHost defines the services that should get synced from the control plane cluster to the cluster.
	FromHost []ServiceMapping `json:"fromHost,omitempty"`
}

type ServiceMapping struct {
	// From sets the service that should get synced. Can be either in the form name or namespace/name.
	From string `json:"from,omitempty"`

	// To sets the target service that it should get synced to. Can be either in the form name or namespace/name.
	To string `json:"to,omitempty"`
}

type ResolveDNS struct {
	// Hostname sets the hostname within the cluster that should be resolved from.
	Hostname string `json:"hostname"`

	// Service sets the cluster service that should be resolved from.
	Service string `json:"service"`

	// Namespace sets the cluster namespace that should be resolved from.
	Namespace string `json:"namespace"`

	// Target sets the DNS target that should get mapped to.
	Target ResolveDNSTarget `json:"target,omitempty"`
}

type ResolveDNSTarget struct {
	// Hostname sets the hostname to use as a DNS target.
	Hostname string `json:"hostname,omitempty"`

	// IP sets the IP to use as a DNS target.
	IP string `json:"ip,omitempty"`

	// HostService sets the host service to target, format is hostNamespace/hostService.
	HostService string `json:"hostService,omitempty"`

	// HostNamespace sets the host namespace to target.
	HostNamespace string `json:"hostNamespace,omitempty"`

	// VClusterService sets a service inside another cluster to target, in the format hostNamespace/vClusterName/vClusterNamespace/vClusterService.
	VClusterService string `json:"vClusterService,omitempty"`
}

type NetworkingAdvanced struct {
	// ClusterDomain sets the Kubernetes cluster domain to use within the cluster.
	ClusterDomain string `json:"clusterDomain,omitempty"`

	// FallbackHostCluster allows falling back dns to the control plane cluster. This is useful if you want to reach host services without
	// any other modification. You will need to provide a namespace for the service, e.g. my-other-service.my-other-namespace
	FallbackHostCluster bool `json:"fallbackHostCluster,omitempty"`

	// ProxyKubelets allows rewriting certain metrics and stats from the Kubelet to "fake" this for applications such as
	// prometheus or other node exporters.
	ProxyKubelets NetworkProxyKubelets `json:"proxyKubelets,omitempty"`
}

type NetworkProxyKubelets struct {
	// ByHostname adds a special vCluster hostname to the nodes where the node can be reached at. This doesn't work
	// for all applications, e.g. Prometheus requires a node IP.
	ByHostname bool `json:"byHostname,omitempty"`

	// ByIP creates a separate service in the control plane cluster for every node that will point to cluster and will be used to
	// route traffic.
	ByIP bool `json:"byIP,omitempty"`
}

// Plugin configures a plugin.
//
// Deprecated: Use Plugins with the top-level plugins field instead.
type Plugin struct {
	Plugins `json:",inline"`

	// Version sets the plugin version, this is only needed for legacy plugins.
	Version string `json:"version,omitempty"`

	// Env sets extra environment variables for the legacy plugin sidecar container.
	Env []any `json:"env,omitempty"`

	// EnvFrom sets the sources to populate environment variables from for the legacy plugin sidecar container.
	EnvFrom []any `json:"envFrom,omitempty"`

	// Lifecycle sets the container lifecycle hooks used for the legacy plugin sidecar container.
	Lifecycle map[string]any `json:"lifecycle,omitempty"`

	// LivenessProbe sets the liveness probe used for the legacy plugin sidecar container.
	LivenessProbe map[string]any `json:"livenessProbe,omitempty"`

	// ReadinessProbe sets the readiness probe used for the legacy plugin sidecar container.
	ReadinessProbe map[string]any `json:"readinessProbe,omitempty"`

	// StartupProbe sets the startup probe used for the legacy plugin sidecar container.
	StartupProbe map[string]any `json:"startupProbe,omitempty"`

	// WorkingDir sets the working directory used for the legacy plugin sidecar container.
	WorkingDir string `json:"workingDir,omitempty"`

	Optional bool `json:"optional,omitempty"`
}

type Plugins struct {
	// Name sets the name of the init-container and NOT the plugin name.
	Name string `json:"name,omitempty"`

	// Image sets the container image that should be used for the plugin.
	Image string `json:"image,omitempty"`

	// ImagePullPolicy sets the pull policy to use for the container image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// Config sets the plugin config to use. This can be arbitrary config used for the plugin.
	Config map[string]any `json:"config,omitempty"`

	// RBAC configures additional rbac for the plugin.
	RBAC PluginsRBAC `json:"rbac,omitempty"`

	// Command sets the command that should be used for the init container.
	Command []string `json:"command,omitempty"`

	// Args sets the arguments that should be used for the init container.
	Args []string `json:"args,omitempty"`

	// SecurityContext sets the container security context used for the init container.
	SecurityContext map[string]any `json:"securityContext,omitempty"`

	// Resources sets the container resources used for the init container.
	Resources map[string]any `json:"resources,omitempty"`

	// VolumeMounts sets extra volume mounts for the init container.
	VolumeMounts []any `json:"volumeMounts,omitempty"`
}

type PluginsRBAC struct {
	// Role defines extra cluster role permissions for the plugin.
	Role PluginsExtraRules `json:"role,omitempty"`

	// ClusterRole defines extra permissions for the cluster's ClusterRole that the plugin requires.
	ClusterRole PluginsExtraRules `json:"clusterRole,omitempty"`
}

type PluginsExtraRules struct {
	// ExtraRules sets extra rbac permissions roles that will be added to role or cluster role.
	ExtraRules []RBACPolicyRule `json:"extraRules,omitempty"`
}

type RBACPolicyRule struct {
	// Verbs lists the verbs that apply to ALL the ResourceKinds contained in this rule. '*' represents all verbs.
	Verbs []string `json:"verbs"`

	// APIGroups sets the name of the APIGroup that contains the resources.  If multiple API groups are specified, any action requested against one of
	// the enumerated resources in any API group will be allowed. "" represents the core API group and "*" represents all API groups.
	APIGroups []string `json:"apiGroups,omitempty"`

	// Resources lists the resources this rule applies to. '*' represents all resources.
	Resources []string `json:"resources,omitempty"`

	// ResourceNames sets an optional white list of names that the rule applies to.  An empty set means that everything is allowed.
	ResourceNames []string `json:"resourceNames,omitempty"`

	// NonResourceURLs lists the partial urls that a user should have access to.  *s are allowed, but only as the full, final step in the path
	// Since non-resource URLs are not namespaced, this field is only applicable for ClusterRoles referenced from a ClusterRoleBinding.
	// Rules can either apply to API resources (such as "pods" or "secrets") or non-resource URL paths (such as "/api"),  but not both.
	NonResourceURLs []string `json:"nonResourceURLs,omitempty"`
}

type ControlPlane struct {
	// Endpoint sets the endpoint of the cluster. This is used to connect to the cluster.
	Endpoint string `json:"endpoint,omitempty"`

	// Distro configures cluster related distro options. A distro cannot be changed after the cluster is created.
	Distro Distro `json:"distro,omitempty"`

	// Standalone configures standalone mode. Standalone mode is set automatically when no container is detected and
	// also implies privateNodes.enabled.
	Standalone Standalone `json:"standalone,omitempty"`

	// BackingStore defines which backing store to use for cluster. If not defined will use embedded database as a default backing store.
	BackingStore BackingStore `json:"backingStore,omitempty"`

	// CoreDNS defines everything related to the coredns that is deployed and used within the cluster.
	CoreDNS CoreDNS `json:"coredns,omitempty"`

	// Proxy defines options for the cluster control plane proxy that is used to do authentication and intercept requests.
	Proxy ControlPlaneProxy `json:"proxy,omitempty"`

	// HostPathMapper configures whether vCluster should rewrite host paths.
	HostPathMapper HostPathMapper `json:"hostPathMapper,omitempty" product:"pro"`

	// Ingress defines options for the control plane ingress deployed by Helm.
	Ingress ControlPlaneIngress `json:"ingress,omitempty"`

	// TLSRoute defines options for the control plane TLS route deployed by Helm.
	TLSRoute ControlPlaneTLSRoute `json:"tlsRoute,omitempty"`

	// Service defines options for the control plane service deployed by Helm.
	Service ControlPlaneService `json:"service,omitempty"`

	// StatefulSet defines options for the control plane StatefulSet deployed by Helm.
	StatefulSet ControlPlaneStatefulSet `json:"statefulSet,omitempty"`

	// ServiceMonitor configures automatic creation of a Prometheus ServiceMonitor that scrapes the cluster's control plane metrics (API server, controller manager, syncer, and the scheduler, etcd or kine when enabled).
	ServiceMonitor ServiceMonitor `json:"serviceMonitor,omitempty"`

	// Advanced configures additional settings for the cluster's control plane.
	Advanced ControlPlaneAdvanced `json:"advanced,omitempty"`
}

func (c ControlPlane) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(c))
}

type ControlPlaneTLSRoute struct {
	// Enabled enables exposing the control plane via a gateway api tls route. Make sure to enable tls passthrough in the gateway via tls.mode to "Passthrough".
	Enabled bool `json:"enabled,omitempty"`

	// APIVersion sets the version of the gateway api tls route.
	APIVersion string `json:"apiVersion,omitempty"`

	// Host sets the hostname where the cluster will be reachable.
	Host string `json:"host,omitempty"`

	// ParentRefs sets the parent references for the TLS route.
	ParentRefs []map[string]any `json:"parentRefs,omitempty"`

	// Spec configures extra tls route options.
	Spec map[string]any `json:"spec,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type KubeVip struct {
	// Enabled enables embedded kube-vip.
	Enabled bool `json:"enabled,omitempty"`

	// Interface sets the network interface on which the VIP is announced.
	Interface string `json:"interface,omitempty"`

	// Gateway sets the gateway address in CIDR notation (e.g., 10.100.0.1/24).
	// This is used to configure policy-based routing for the VIP and must include the subnet prefix.
	Gateway string `json:"gateway,omitempty"`
}

type ControlPlaneStatefulSet struct {
	// HighAvailability configures options related to high availability.
	HighAvailability ControlPlaneHighAvailability `json:"highAvailability,omitempty"`

	// Resources sets the resource requests and limits for the statefulSet container.
	Resources Resources `json:"resources,omitempty"`

	// Scheduling configures options related to scheduling.
	Scheduling ControlPlaneScheduling `json:"scheduling,omitempty"`

	// Security defines pod or container security context.
	Security ControlPlaneSecurity `json:"security,omitempty"`

	// Probes enables or disables the main container probes.
	Probes ControlPlaneProbes `json:"probes,omitempty"`

	// Persistence defines options around persistence for the statefulSet.
	Persistence ControlPlanePersistence `json:"persistence,omitempty"`

	// EnableServiceLinks enables service links for the StatefulSet pod.
	EnableServiceLinks *bool `json:"enableServiceLinks,omitempty"`

	LabelsAndAnnotations `json:",inline"`

	// Pods sets additional labels or annotations for the statefulSet pods.
	Pods LabelsAndAnnotations `json:"pods,omitempty"`

	// Image sets the image for the controlPlane statefulSet container.
	// It defaults to the loft-sh/vcluster-pro image, which includes optional commercial modules that are turned off by default.
	// If you still want to use the pure OSS build, set the repository to 'loft-sh/vcluster-oss'.
	Image Image `json:"image,omitempty"`

	// ImagePullPolicy sets the policy for how to pull the image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// WorkingDir specifies in what folder the main process should get started.
	WorkingDir string `json:"workingDir,omitempty"`

	// Command overrides the main command.
	Command []string `json:"command,omitempty"`

	// Args overrides the main arguments.
	Args []string `json:"args,omitempty"`

	// Env sets additional environment variables for the statefulSet container.
	Env []map[string]any `json:"env,omitempty"`

	// DNSPolicy sets the DNS policy for the pod.
	DNSPolicy DNSPolicy `json:"dnsPolicy,omitempty"`

	// DNSConfig specifies the DNS parameters of a pod.
	DNSConfig *PodDNSConfig `json:"dnsConfig,omitempty"`

	// InitContainers sets additional init containers for the statefulSet.
	InitContainers []any `json:"initContainers,omitempty"`

	// SidecarContainers sets additional sidecar containers for the statefulSet.
	SidecarContainers []any `json:"sidecarContainers,omitempty"`

	// HostAliases adds custom entries to the /etc/hosts file of each Pod created.
	HostAliases []corev1.HostAlias `json:"hostAliases,omitempty"`

	// RuntimeClassName sets the runtime class for the statefulSet pods.
	RuntimeClassName string `json:"runtimeClassName,omitempty"`
}

type Distro struct {
	// K8S configures K8s relevant settings.
	K8S DistroK8s `json:"k8s,omitempty"`
}

type DistroK8s struct {
	// Enabled enables the K8s distro. Only one distro can be enabled at the same time.
	Enabled bool `json:"enabled,omitempty"`

	// Version sets the Kubernetes version to use.
	Version string `json:"version,omitempty"`

	// APIServer configures the api server, including whether it is enabled and how it starts.
	APIServer DistroContainerEnabled `json:"apiServer,omitempty"`

	// ControllerManager configures the controller manager, including whether it is enabled and how it starts.
	ControllerManager DistroContainerEnabled `json:"controllerManager,omitempty"`

	// Scheduler configures the scheduler, including whether it is enabled and how it starts.
	Scheduler DistroContainerEnabled `json:"scheduler,omitempty"`

	DistroCommon `json:",inline"`
}

type DistroCommon struct {
	// Image sets the distro image.
	Image Image `json:"image,omitempty"`

	// ImagePullPolicy sets the pull policy for the distro image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// Env sets extra environment variables to use for the main container and NOT the init container.
	Env []map[string]any `json:"env,omitempty"`

	// Resources sets resources for the distro init container.
	Resources map[string]any `json:"resources,omitempty"`

	// SecurityContext sets security options for the distro init container.
	SecurityContext map[string]any `json:"securityContext,omitempty"`
}

type DistroContainerEnabled struct {
	// Enabled enables this container.
	Enabled bool `json:"enabled,omitempty"`

	// Command sets the command to start the distro binary. This will override the existing command.
	Command []string `json:"command,omitempty"`

	// ExtraArgs sets additional arguments to pass to the distro binary.
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

type Image struct {
	// Registry sets the registry of the container image, e.g. my-registry.com or ghcr.io. This setting can be globally
	// overridden via the controlPlane.advanced.defaultImageRegistry option. Empty means docker hub.
	Registry string `json:"registry,omitempty"`

	// Repository sets the repository of the container image, e.g. my-repo/my-image.
	Repository string `json:"repository,omitempty"`

	// Tag sets the tag of the container image, which is the default version.
	Tag string `json:"tag,omitempty"`
}

// UnmarshalJSON makes the schema change from string to Image backwards compatible.
func (i *Image) UnmarshalJSON(data []byte) error {
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		ParseImageRef(str, i)
		return nil
	}

	type Alias Image
	var aux Alias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*i = Image(aux)
	return nil
}

// UnmarshalYAML makes the schema change from string to Image backwards compatible.
func (i *Image) UnmarshalYAML(node *yamlv3.Node) error {
	if node.Kind == yamlv3.ScalarNode {
		ParseImageRef(node.Value, i)
		return nil
	}

	type Alias Image
	var aux Alias
	if err := node.Decode(&aux); err != nil {
		return err
	}
	*i = Image(aux)
	return nil
}

func (i *Image) String() (ref string) {
	if i == nil {
		return
	}

	if i.Registry != "" {
		ref = i.Registry + "/"
	}
	
	if isDockerHub(i.Registry) && i.Repository != "" && !strings.ContainsRune(i.Repository, '/') {
		ref += "library/"
	}
	ref += i.Repository

	if i.Tag != "" {
		ref += ":" + i.Tag
	}

	return ref
}

const (
	dockerHubRegistry      = "index.docker.io"
	dockerHubRegistryAlias = "docker.io"
)

// isDockerHub reports whether the registry refers to Docker Hub. The
// "library/" namespace is a Docker Hub implementation detail and must not be
// applied to any other registry
func isDockerHub(registry string) bool {
	return registry == dockerHubRegistry || registry == dockerHubRegistryAlias
}

type ImagePullSecretName struct {
	// Name sets the name of the image pull secret to use.
	Name string `json:"name,omitempty"`
}

type VirtualClusterKubeConfig struct {
	// KubeConfig sets the cluster kubeconfig path.
	KubeConfig string `json:"kubeConfig,omitempty"`

	// ServerCAKey sets the server ca key path.
	ServerCAKey string `json:"serverCAKey,omitempty"`

	// ServerCACert sets the server ca cert path.
	ServerCACert string `json:"serverCACert,omitempty"`

	// ClientCACert sets the client ca cert path.
	ClientCACert string `json:"clientCACert,omitempty"`

	// ClientCAKey sets the client ca key path.
	ClientCAKey string `json:"clientCAKey,omitempty"`

	// RequestHeaderCACert sets the request header ca cert path.
	RequestHeaderCACert string `json:"requestHeaderCACert,omitempty"`
}

type BackingStore struct {
	// Etcd configures etcd as the backend for the cluster.
	Etcd Etcd `json:"etcd,omitempty"`

	// Database configures a database backend as the backend for the cluster. This uses a project called kine under the hood which is a shim for bridging Kubernetes and relational databases.
	Database Database `json:"database,omitempty"`
}

type Database struct {
	// Embedded configures an embedded database (sqlite) as the backend for the cluster.
	Embedded DatabaseKine `json:"embedded,omitempty"`

	// External configures an external database as the backend for the cluster.
	External ExternalDatabaseKine `json:"external,omitempty"`
}

type ExternalDatabaseKine struct {
	DatabaseKine

	// Connector specifies a secret located in a connected vCluster Platform that contains database server connection information
	// to be used by Platform to create a database and database user for the cluster.
	// and non-privileged user. A kine endpoint should be created using the database and user on Platform registration.
	// This is optional.
	Connector string `json:"connector,omitempty"`
}

type DatabaseKine struct {
	// Enabled enables the database.
	Enabled bool `json:"enabled,omitempty"`

	// DataSource sets the kine dataSource to use for the database. This depends on the database format.
	// This is optional for the external database. Examples:
	// * mysql: mysql://username:password@tcp(hostname:3306)/vcluster
	// * postgres: postgres://username:password@hostname:5432/vcluster
	DataSource string `json:"dataSource,omitempty"`

	// IdentityProvider sets the kine identity provider to use when generating temporary authentication tokens for enhanced security.
	// This is optional for the external database. Examples:
	// * aws: RDS IAM Authentication
	IdentityProvider string `json:"identityProvider,omitempty"`

	// KeyFile sets the key file to use for the database. This is optional.
	KeyFile string `json:"keyFile,omitempty"`

	// CertFile sets the cert file to use for the database. This is optional.
	CertFile string `json:"certFile,omitempty"`

	// CaFile sets the ca file to use for the database. This is optional.
	CaFile string `json:"caFile,omitempty"`

	// ExtraArgs sets additional arguments to pass to Kine.
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

type Etcd struct {
	// Embedded configures embedded etcd as a storage backend for the cluster.
	Embedded EtcdEmbedded `json:"embedded,omitempty" product:"pro"`

	// Deploy configures an external etcd that is deployed by the helm chart.
	Deploy EtcdDeploy `json:"deploy,omitempty"`

	// External configures a self-hosted external etcd that is not deployed by the helm chart.
	External EtcdExternal `json:"external,omitempty"`
}

func (e Etcd) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(e))
}

type EtcdExternal struct {
	// Enabled enables the external etcd.
	Enabled bool `json:"enabled,omitempty"`

	// Endpoint sets the endpoint of the external etcd server, e.g. my-example-service:2379.
	Endpoint string `json:"endpoint,omitempty"`

	// TLS defines the tls configuration for the external etcd server.
	TLS EtcdExternalTLS `json:"tls,omitempty"`
}

// EtcdExternalTLS defines tls for external etcd server.
type EtcdExternalTLS struct {
	// CaFile sets the path to the ca file.
	CaFile string `json:"caFile,omitempty"`

	// CertFile sets the path to the cert file.
	CertFile string `json:"certFile,omitempty"`

	// KeyFile sets the path to the key file.
	KeyFile string `json:"keyFile,omitempty"`
}

type EtcdEmbedded struct {
	// Enabled enables the embedded etcd.
	Enabled bool `json:"enabled,omitempty" product:"pro"`

	// MigrateFromDeployedEtcd determines whether vCluster should migrate from the deployed external etcd to embedded etcd.
	MigrateFromDeployedEtcd bool `json:"migrateFromDeployedEtcd,omitempty"`

	// SnapshotCount defines the number of snapshots to keep for the embedded etcd. Defaults to 10000 if less than 1.
	SnapshotCount int `json:"snapshotCount,omitempty"`

	// DefragTimeout defines how long the etcd defragmentation on startup may take, e.g. "5m".
	// vCluster fails to start if exceeded. Set to "0s" to skip the defragmentation on startup.
	// It also bounds each member's defragmentation in a scheduled run, where "0s" means the default of 5m.
	DefragTimeout Duration `json:"defragTimeout,omitempty" product:"pro"`

	// DefragSchedule defragments the etcd members on a cron schedule while vCluster runs, e.g. "0 3 * * 0".
	// The etcd leader defragments one member at a time and only when all members are healthy and caught up.
	// Members with little reclaimable space are skipped. Prefix the schedule with a time zone to set one,
	// e.g. "CRON_TZ=Europe/Berlin 0 3 * * 0", otherwise the control plane's local time is used.
	// API requests to a control plane wait while its etcd member is defragmented. On a single-member cluster
	// this can temporarily interrupt API access, so schedule it during a maintenance window.
	// Empty disables scheduled defragmentation.
	DefragSchedule string `json:"defragSchedule,omitempty" product:"pro"`

	// ExtraArgs sets additional arguments to pass to the embedded etcd.
	ExtraArgs []string `json:"extraArgs,omitempty"`
}

func (e EtcdEmbedded) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(e))
}

type EtcdDeploy struct {
	// Enabled enables deployment of an external etcd.
	Enabled bool `json:"enabled,omitempty"`

	// StatefulSet configures options for the external etcd statefulSet.
	StatefulSet EtcdDeployStatefulSet `json:"statefulSet,omitempty"`

	// Service configures options for the external etcd service.
	Service EtcdDeployService `json:"service,omitempty"`

	// HeadlessService configures options for the external etcd headless service.
	HeadlessService EtcdDeployHeadlessService `json:"headlessService,omitempty"`
}

type EtcdDeployService struct {
	// Enabled enables deployment of the etcd service.
	Enabled bool `json:"enabled,omitempty"`

	// Annotations sets extra annotations for the external etcd service.
	Annotations map[string]string `json:"annotations,omitempty"`
}

type EtcdDeployHeadlessService struct {
	// Annotations sets extra annotations for the external etcd headless service.
	Annotations map[string]string `json:"annotations,omitempty"`
}

type EtcdDeployStatefulSet struct {
	// Enabled enables deployment of the statefulSet.
	Enabled bool `json:"enabled,omitempty"`

	// EnableServiceLinks enables service links for the StatefulSet pod.
	EnableServiceLinks *bool `json:"enableServiceLinks,omitempty"`

	// Image sets the image to use for the external etcd statefulSet.
	Image Image `json:"image,omitempty"`

	// ImagePullPolicy sets the pull policy for the external etcd image.
	ImagePullPolicy string `json:"imagePullPolicy,omitempty"`

	// Env sets extra environment variables.
	Env []map[string]any `json:"env,omitempty"`

	// ExtraArgs sets extra arguments that are appended to the etcd command.
	ExtraArgs []string `json:"extraArgs,omitempty"`

	// Resources sets the resources the etcd can consume.
	Resources Resources `json:"resources,omitempty"`

	// Pods defines extra metadata for the etcd pods.
	Pods LabelsAndAnnotations `json:"pods,omitempty"`

	// HighAvailability configures high availability options.
	HighAvailability ExternalEtcdHighAvailability `json:"highAvailability,omitempty"`

	// Scheduling configures scheduling options for the etcd pods.
	Scheduling ControlPlaneScheduling `json:"scheduling,omitempty"`

	// Security configures security options for the etcd pods.
	Security ControlPlaneSecurity `json:"security,omitempty"`

	// Persistence configures persistence options for the etcd pods.
	Persistence ExternalEtcdPersistence `json:"persistence,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type Resources struct {
	// Limits sets resource limits for the container.
	Limits map[string]any `json:"limits,omitempty"`

	// Requests sets minimal resources that will be consumed by the container.
	Requests map[string]any `json:"requests,omitempty"`
}

type ExternalEtcdHighAvailability struct {
	// Replicas sets the amount of pods to use.
	Replicas int `json:"replicas,omitempty"`
}

type HostPathMapper struct {
	// Enabled enables the host path mapper.
	Enabled bool `json:"enabled,omitempty"`

	// Central determines whether the central host path mapper will be used.
	Central bool `json:"central,omitempty"`
}

type CoreDNS struct {
	// Enabled enables coredns.
	Enabled bool `json:"enabled,omitempty"`

	// Embedded determines whether vCluster will start the embedded coredns service within the control-plane and not as a separate deployment. This is a PRO feature.
	Embedded bool `json:"embedded,omitempty" product:"pro"`

	// Security defines pod or container security context.
	Security ControlPlaneSecurity `json:"security,omitempty"`

	// Service configures extra options for the coredns service deployed within the cluster.
	Service CoreDNSService `json:"service,omitempty"`

	// Deployment configures extra options for the coredns deployment deployed within the cluster.
	Deployment CoreDNSDeployment `json:"deployment,omitempty"`

	// OverwriteConfig overwrites the coredns config.
	OverwriteConfig string `json:"overwriteConfig,omitempty"`

	// OverwriteManifests overwrites the coredns manifests used to deploy coredns.
	OverwriteManifests string `json:"overwriteManifests,omitempty"`

	// PriorityClassName specifies the priority class name for the CoreDNS pods.
	PriorityClassName string `json:"priorityClassName,omitempty"`
}

func (c CoreDNS) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(c))
}

// NodeAutoscalingEnabled reports whether vCluster itself scales the coredns
// deployment with the number of nodes. Embedded coredns runs inside the control
// plane and has no deployment, and with mode External another autoscaler sets
// the replica count.
func (c CoreDNS) NodeAutoscalingEnabled() bool {
	autoscaling := c.Deployment.Autoscaling
	return c.Enabled && !c.Embedded && autoscaling.Enabled && autoscaling.Mode != CoreDNSAutoscalingModeExternal
}

type CoreDNSService struct {
	// Spec configures extra options for the coredns service.
	Spec map[string]any `json:"spec,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type CoreDNSDeployment struct {
	// Image sets the coredns image to use.
	Image string `json:"image,omitempty"`

	// Replicas sets the amount of coredns pods to run. While autoscaling is enabled, it is only used with mode External, as the amount coredns is created with.
	Replicas int `json:"replicas,omitempty"`

	// Autoscaling lets an autoscaler set the amount of coredns pods instead of replicas.
	Autoscaling CoreDNSAutoscaling `json:"autoscaling,omitempty"`

	// NodeSelector sets the node selector to use for coredns.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Affinity sets the affinity to apply to the pod.
	Affinity map[string]any `json:"affinity,omitempty"`

	// Tolerations sets the tolerations to apply to the pod.
	Tolerations []map[string]any `json:"tolerations,omitempty"`

	// Resources sets the desired resources for coredns.
	Resources Resources `json:"resources,omitempty"`

	// Pods sets additional metadata for the coredns pods.
	Pods LabelsAndAnnotations `json:"pods,omitempty"`

	LabelsAndAnnotations `json:",inline"`

	// TopologySpreadConstraints sets the topology spread constraints for the CoreDNS pod.
	TopologySpreadConstraints []any `json:"topologySpreadConstraints,omitempty"`
}

// CoreDNSAutoscalingMode is the autoscaler that sets the amount of coredns pods while autoscaling is enabled.
type CoreDNSAutoscalingMode string

const (
	// CoreDNSAutoscalingModeNodes lets vCluster scale coredns with the number of nodes in the cluster.
	CoreDNSAutoscalingModeNodes CoreDNSAutoscalingMode = "Nodes"
	// CoreDNSAutoscalingModeExternal leaves the amount of coredns pods to an autoscaler that vCluster does not run.
	CoreDNSAutoscalingModeExternal CoreDNSAutoscalingMode = "External"
)

type CoreDNSAutoscaling struct {
	// Enabled determines whether an autoscaler sets the amount of coredns pods instead of replicas. Mode selects the autoscaler.
	Enabled bool `json:"enabled,omitempty"`

	// Mode selects the autoscaler that sets the amount of coredns pods. With Nodes, vCluster scales coredns with the number of nodes in the cluster and corrects an amount that something else has set. With External, vCluster creates coredns with replicas and then keeps the amount that is set on the coredns deployment, so that a HorizontalPodAutoscaler or another autoscaler can scale it. Defaults to Nodes.
	Mode CoreDNSAutoscalingMode `json:"mode,omitempty" jsonschema:"enum=Nodes,enum=External"`

	// NodesPerReplica sets the number of nodes that one coredns pod serves. vCluster runs one coredns pod for every nodesPerReplica nodes, rounded up. A lower value runs more coredns pods. On shared nodes, unless sync.fromHost.nodes selects all nodes, the cluster only lists the nodes that run its pods, coredns pods included, so with a value of 1 every new coredns pod can add a node and the amount of coredns pods can keep growing up to maxReplicas. Only used with mode Nodes.
	NodesPerReplica int `json:"nodesPerReplica,omitempty"`

	// MinReplicas sets the lowest amount of coredns pods to run. A cluster with fewer than two nodes runs a single coredns pod regardless. Only used with mode Nodes.
	MinReplicas int `json:"minReplicas,omitempty"`

	// MaxReplicas sets the highest amount of coredns pods to run. Only used with mode Nodes.
	MaxReplicas int `json:"maxReplicas,omitempty"`
}

type ControlPlaneProxy struct {
	// BindAddress sets the bind address under which vCluster will expose the proxy.
	BindAddress string `json:"bindAddress,omitempty"`

	// Port sets the port under which vCluster will expose the proxy. Changing port is currently not supported.
	Port int `json:"port,omitempty"`

	// ExtraSANs sets extra hostnames to sign the vCluster proxy certificate for.
	ExtraSANs []string `json:"extraSANs,omitempty"`
}

type ControlPlaneService struct {
	// Enabled enables the control plane service.
	Enabled bool `json:"enabled,omitempty"`

	// Spec configures extra service options.
	Spec map[string]any `json:"spec,omitempty"`

	// KubeletNodePort sets the node port where the fake kubelet is exposed. Defaults to 0.
	KubeletNodePort int `json:"kubeletNodePort,omitempty"`

	// HTTPSNodePort sets the node port where https is exposed. Defaults to 0.
	HTTPSNodePort int `json:"httpsNodePort,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type ControlPlaneIngress struct {
	// Enabled enables the control plane ingress.
	Enabled bool `json:"enabled,omitempty"`

	// Host sets the hostname where the cluster will be reachable.
	Host string `json:"host,omitempty"`

	// PathType sets the path type of the ingress.
	PathType string `json:"pathType,omitempty"`

	// Spec configures extra ingress options.
	Spec map[string]any `json:"spec,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type ControlPlaneHighAvailability struct {
	// Replicas sets the amount of replicas to use for the statefulSet.
	Replicas int32 `json:"replicas,omitempty"`

	// LeaseDuration sets the time to lease for the leader.
	LeaseDuration int `json:"leaseDuration,omitempty"`

	// RenewDeadline sets the deadline to renew a lease for the leader.
	RenewDeadline int `json:"renewDeadline,omitempty"`

	// RetryPeriod sets the time until a replica will retry to get a lease.
	RetryPeriod int `json:"retryPeriod,omitempty"`
}

type ControlPlaneAdvanced struct {
	// DefaultImageRegistry sets a prefix used for all internal images deployed by vCluster or Helm. This makes it easy to
	// upload all required vCluster images to a single private repository and set this value. Workload images are not affected by this.
	DefaultImageRegistry string `json:"defaultImageRegistry,omitempty"`

	// VirtualScheduler configures whether a scheduler should be used within the cluster or the scheduling decision for workloads will be made by the control plane cluster.
	//
	// Deprecated: Use ControlPlane.Distro.K8S.Scheduler instead.
	VirtualScheduler EnableSwitch `json:"virtualScheduler,omitempty"`

	// ServiceAccount configures the service account of the cluster's control plane.
	ServiceAccount ControlPlaneServiceAccount `json:"serviceAccount,omitempty"`

	// WorkloadServiceAccount configures the service account that will be used for the workloads that run within the cluster.
	WorkloadServiceAccount ControlPlaneWorkloadServiceAccount `json:"workloadServiceAccount,omitempty"`

	// HeadlessService configures the headless service used for the control plane StatefulSet.
	HeadlessService ControlPlaneHeadlessService `json:"headlessService,omitempty"`

	// Konnectivity configures dedicated konnectivity. This is only available when privateNodes.enabled is true.
	Konnectivity Konnectivity `json:"konnectivity,omitempty"`

	// Registry allows enabling an embedded docker image registry in vCluster. This is useful for air-gapped environments or when you don't have a public registry available to distribute images.
	Registry Registry `json:"registry,omitempty"`

	// CloudControllerManager configures the embedded cloud controller manager. This is only available when private nodes are enabled.
	// The cloud controller manager is responsible for setting the node's ip addresses as well as the provider id for the node and other node metadata.
	CloudControllerManager CloudControllerManager `json:"cloudControllerManager,omitempty"`

	// GlobalMetadata sets metadata that will be added to all resources deployed by Helm.
	GlobalMetadata ControlPlaneGlobalMetadata `json:"globalMetadata,omitempty"`

	// KubeVip configures embedded kube-vip that announces the cluster endpoint IP on layer 2.
	KubeVip KubeVip `json:"kubeVip,omitempty"`

	// PodDisruptionBudget limits how many pods of an application can be voluntarily disrupted at once
	// to ensure availability during maintenance or scaling operations.
	PodDisruptionBudget PodDisruptionBudget `json:"podDisruptionBudget,omitempty"`
}

type Registry struct {
	// Enabled enables the embedded registry.
	Enabled bool `json:"enabled,omitempty"`

	// AnonymousPull enables anonymous pull for the embedded registry. This allows anybody to pull images from the registry without authentication.
	AnonymousPull bool `json:"anonymousPull,omitempty"`

	// Config sets the regular docker registry config. See https://distribution.github.io/distribution/about/configuration/ for more details.
	Config any `json:"config,omitempty"`
}

type ControlPlaneHeadlessService struct {
	// Annotations sets extra annotations for this resource.
	Annotations map[string]string `json:"annotations,omitempty"`

	// Labels sets extra labels for this resource.
	Labels map[string]string `json:"labels,omitempty"`
}

type Proxy struct {
	// CustomResources maps resource keys (format: "kind.apiGroup/version") to proxy configuration.
	CustomResources map[string]CustomResourceProxy `json:"customResources,omitempty"`
}

type AccessResourcesMode string

const (
	AccessResourcesModeOwned AccessResourcesMode = "owned"
	AccessResourcesModeAll   AccessResourcesMode = "all"
)

type CustomResourceProxy struct {
	// Enabled enables this resource proxy.
	Enabled bool `json:"enabled,omitempty"`

	// TargetVirtualCluster sets the target cluster for the custom resource proxy.
	TargetVirtualCluster VirtualClusterRef `json:"targetVirtualCluster"`

	// AccessResources defines which resources should be accessible in the proxy.
	AccessResources AccessResourcesMode `json:"accessResources,omitempty"`

	// ForwardCallerIdentity tells the target cluster who made each proxied request. When enabled, the proxy
	// impersonates its own platform identity on the target and adds the caller's username and groups as the
	// user extras "vcluster.com/origin-user" and "vcluster.com/origin-groups", where audit events and admission
	// policies on the target can read them. The target cluster has to allow this cluster's platform identity to
	// impersonate itself, its own groups and these two user extras. Proxied requests are rejected until it does.
	ForwardCallerIdentity EnableSwitch `json:"forwardCallerIdentity,omitempty"`
}

// VirtualClusterRef is a reference to a cluster within the platform.
type VirtualClusterRef struct {
	// Name sets the name of the target cluster.
	Name string `json:"name" jsonschema:"required,minLength=1,pattern=^[a-z0-9]([-a-z0-9]*[a-z0-9])?$"`

	// Project sets the project of the target cluster. If empty, defaults to the same project as the source cluster.
	Project string `json:"project,omitempty" jsonschema:"pattern=^[a-z0-9]([-a-z0-9]*[a-z0-9])?$"`
}

type ExternalEtcdPersistence struct {
	// VolumeClaim configures the persistent volume claim.
	VolumeClaim ExternalEtcdPersistenceVolumeClaim `json:"volumeClaim,omitempty"`

	// VolumeClaimTemplates defines the volumeClaimTemplates for the statefulSet.
	VolumeClaimTemplates []map[string]any `json:"volumeClaimTemplates,omitempty"`

	// AddVolumes defines extra volumes for the pod.
	AddVolumes []map[string]any `json:"addVolumes,omitempty"`

	// AddVolumeMounts defines extra volume mounts for the container.
	AddVolumeMounts []VolumeMount `json:"addVolumeMounts,omitempty"`
}

type ExternalEtcdPersistenceVolumeClaim struct {
	// Enabled enables deploying a persistent volume claim.
	Enabled bool `json:"enabled,omitempty"`

	// AccessModes sets the persistent volume claim access modes.
	AccessModes []string `json:"accessModes,omitempty"`

	// RetentionPolicy sets the persistent volume claim retention policy.
	RetentionPolicy string `json:"retentionPolicy,omitempty"`

	// Size sets the persistent volume claim storage size.
	Size string `json:"size,omitempty"`

	// StorageClass sets the persistent volume claim storage class.
	StorageClass string `json:"storageClass,omitempty"`
}

type ControlPlanePersistence struct {
	// VolumeClaim configures the persistent volume claim.
	VolumeClaim VolumeClaim `json:"volumeClaim,omitempty"`

	// VolumeClaimTemplates defines the volumeClaimTemplates for the statefulSet.
	VolumeClaimTemplates []map[string]any `json:"volumeClaimTemplates,omitempty"`

	// DataVolume overrides the dataVolume. Only works correctly if volumeClaim.enabled=false.
	DataVolume []map[string]any `json:"dataVolume,omitempty"`

	// BinariesVolume defines a binaries volume that is used to retrieve
	// distro specific executables to be run by the syncer controller.
	// This volume doesn't need to be persistent.
	BinariesVolume []map[string]any `json:"binariesVolume,omitempty"`

	// AddVolumes defines extra volumes for the pod.
	AddVolumes []map[string]any `json:"addVolumes,omitempty"`

	// AddVolumeMounts defines extra volume mounts for the container.
	AddVolumeMounts []VolumeMount `json:"addVolumeMounts,omitempty"`
}

type VolumeClaim struct {
	// Enabled enables deploying a persistent volume claim. If auto, vCluster will automatically determine
	// based on the chosen distro and other options if this is required.
	Enabled StrBool `json:"enabled,omitempty" jsonschema:"oneof_type=string;boolean"`

	// AccessModes sets the persistent volume claim access modes.
	AccessModes []string `json:"accessModes,omitempty"`

	// RetentionPolicy sets the persistent volume claim retention policy.
	RetentionPolicy string `json:"retentionPolicy,omitempty"`

	// Size sets the persistent volume claim storage size.
	Size string `json:"size,omitempty"`

	// StorageClass sets the persistent volume claim storage class.
	StorageClass string `json:"storageClass,omitempty"`
}

// VolumeMount describes a mounting of a Volume within a container.
type VolumeMount struct {
	// Name sets a name that must match the Name of a Volume.
	Name string `protobuf:"bytes,1,opt,name=name" json:"name"`

	// ReadOnly mounts the volume read-only if true, read-write otherwise (false or unspecified).
	// Defaults to false.
	ReadOnly bool `protobuf:"varint,2,opt,name=readOnly" json:"readOnly,omitempty"`

	// MountPath sets the path within the container at which the volume should be mounted.  Must
	// not contain ':'.
	MountPath string `protobuf:"bytes,3,opt,name=mountPath" json:"mountPath"`

	// SubPath sets the path within the volume from which the container's volume should be mounted.
	// Defaults to "" (volume's root).
	SubPath string `protobuf:"bytes,4,opt,name=subPath" json:"subPath,omitempty"`

	// MountPropagation determines how mounts are propagated from the host
	// to container and the other way around.
	// When not set, MountPropagationNone is used.
	// This field is beta in 1.10.
	MountPropagation *string `protobuf:"bytes,5,opt,name=mountPropagation,casttype=MountPropagationMode" json:"mountPropagation,omitempty"`

	// SubPathExpr sets the expanded path within the volume from which the container's volume should be mounted.
	// Behaves similarly to SubPath but environment variable references $(VAR_NAME) are expanded using the container's environment.
	// Defaults to "" (volume's root).
	// SubPathExpr and SubPath are mutually exclusive.
	SubPathExpr string `protobuf:"bytes,6,opt,name=subPathExpr" json:"subPathExpr,omitempty"`
}

type ControlPlaneScheduling struct {
	// NodeSelector sets the node selector to apply to the pod.
	NodeSelector map[string]any `json:"nodeSelector,omitempty"`

	// Affinity sets the affinity to apply to the pod.
	Affinity map[string]any `json:"affinity,omitempty"`

	// Tolerations sets the tolerations to apply to the pod.
	Tolerations []map[string]any `json:"tolerations,omitempty"`

	// PriorityClassName sets the priority class name for the pod.
	PriorityClassName string `json:"priorityClassName,omitempty"`

	// PodManagementPolicy sets the statefulSet pod management policy.
	PodManagementPolicy string `json:"podManagementPolicy,omitempty"`

	// TopologySpreadConstraints sets the topology spread constraints for the pod.
	TopologySpreadConstraints []any `json:"topologySpreadConstraints,omitempty"`
}

type ControlPlaneServiceAccount struct {
	// Enabled enables deploying the service account.
	Enabled bool `json:"enabled,omitempty"`

	// Name specifies what name to use for the service account.
	Name string `json:"name,omitempty"`

	// ImagePullSecrets defines extra image pull secrets for the service account.
	ImagePullSecrets []ImagePullSecretName `json:"imagePullSecrets,omitempty"`

	// Annotations sets extra annotations for this resource.
	Annotations map[string]string `json:"annotations,omitempty"`

	// Labels sets extra labels for this resource.
	Labels map[string]string `json:"labels,omitempty"`
}

type ControlPlaneWorkloadServiceAccount struct {
	// Enabled enables deploying the service account for the workloads.
	Enabled bool `json:"enabled,omitempty"`

	// Name specifies what name to use for the service account for the cluster workloads.
	Name string `json:"name,omitempty"`

	// ImagePullSecrets defines extra image pull secrets for the workload service account.
	ImagePullSecrets []ImagePullSecretName `json:"imagePullSecrets,omitempty"`

	// Annotations sets extra annotations for this resource.
	Annotations map[string]string `json:"annotations,omitempty"`

	// Labels sets extra labels for this resource.
	Labels map[string]string `json:"labels,omitempty"`
}

type ControlPlaneProbes struct {
	// LivenessProbe configures whether the liveness probe for the container should be enabled.
	LivenessProbe LivenessProbe `json:"livenessProbe,omitempty"`

	// ReadinessProbe configures whether the readiness probe for the container should be enabled.
	ReadinessProbe ReadinessProbe `json:"readinessProbe,omitempty"`

	// StartupProbe configures whether the startup probe for the container should be enabled.
	StartupProbe StartupProbe `json:"startupProbe,omitempty"`
}

// LivenessProbe defines the configuration for the liveness probe.
// A liveness probe checks if the container is still running.
// If it fails, Kubernetes will restart the container.
type LivenessProbe struct {
	EnableSwitch

	// FailureThreshold sets the number of consecutive failures for the probe to be considered failed.
	FailureThreshold int `json:"failureThreshold,omitempty"`

	// InitialDelaySeconds sets the time (in seconds) to wait before starting the liveness probe.
	InitialDelaySeconds int `json:"initialDelaySeconds,omitempty"`

	// TimeoutSeconds sets the maximum duration (in seconds) that the probe will wait for a response.
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`

	// PeriodSeconds sets the frequency (in seconds) to perform the probe.
	PeriodSeconds int `json:"periodSeconds,omitempty"`
}

// ReadinessProbe defines the configuration for the readiness probe.
// A readiness probe checks if the container is ready to accept traffic.
// If it fails, Kubernetes removes the pod from the Service endpoints.
type ReadinessProbe struct {
	EnableSwitch

	// FailureThreshold sets the number of consecutive failures for the probe to be considered failed.
	FailureThreshold int `json:"failureThreshold,omitempty"`

	// TimeoutSeconds sets the maximum duration (in seconds) that the probe will wait for a response.
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`

	// PeriodSeconds sets the frequency (in seconds) to perform the probe.
	PeriodSeconds int `json:"periodSeconds,omitempty"`
}

// StartupProbe defines the configuration for the startup probe.
// A startup probe checks if the application within the container has started.
// While the startup probe is failing, other probes are disabled.
type StartupProbe struct {
	EnableSwitch

	// FailureThreshold sets the number of consecutive failures allowed before failing the pod.
	FailureThreshold int `json:"failureThreshold,omitempty"`

	// TimeoutSeconds sets the maximum duration (in seconds) that the probe will wait for a response.
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`

	// PeriodSeconds sets the frequency (in seconds) to perform the probe.
	PeriodSeconds int `json:"periodSeconds,omitempty"`
}

type ControlPlaneSecurity struct {
	// PodSecurityContext specifies security context options on the pod level.
	PodSecurityContext map[string]any `json:"podSecurityContext,omitempty"`

	// ContainerSecurityContext specifies security context options on the container level.
	ContainerSecurityContext map[string]any `json:"containerSecurityContext,omitempty"`
}

type ControlPlaneGlobalMetadata struct {
	// Annotations sets extra annotations for this resource.
	Annotations map[string]string `json:"annotations,omitempty"`
}

type PodDisruptionBudget struct {
	// Enabled enables the pod disruption budget.
	Enabled bool `json:"enabled,omitempty"`
	// MinAvailable sets the minimum number or percentage of available pods.
	MinAvailable any `json:"minAvailable,omitempty"`
	// MaxUnavailable sets the maximum number or percentage of unavailable pods.
	MaxUnavailable any `json:"maxUnavailable,omitempty"`
	// UnhealthyPodEvictionPolicy defines the criteria when unhealthy pods should be considered for eviction.
	// Currently supported values are:
	// * IfHealthyBudget - pods that are in the Running phase but not yet healthy are considered disrupted
	//	and may be evicted even if the PodDisruptionBudget criteria are not met.
	// * AlwaysAllow - pods that are in the Running phase but not yet healthy are considered disrupted
	//	and can be evicted regardless of whether the criteria in a PDB is met.
	UnhealthyPodEvictionPolicy *policyv1.UnhealthyPodEvictionPolicyType `json:"unhealthyPodEvictionPolicy,omitempty"`
}

type LabelsAndAnnotations struct {
	// Annotations sets extra annotations for this resource.
	Annotations map[string]string `json:"annotations,omitempty"`

	// Labels sets extra labels for this resource.
	Labels map[string]string `json:"labels,omitempty"`
}

type Policies struct {
	// NetworkPolicy configures the network policy.
	NetworkPolicy NetworkPolicy `json:"networkPolicy,omitempty"`

	// PodSecurityStandard sets the pod security standard that can be enforced, which can be one of: empty (""), baseline, restricted or privileged.
	PodSecurityStandard string `json:"podSecurityStandard,omitempty"`

	// ResourceQuota configures the resource quota.
	ResourceQuota ResourceQuota `json:"resourceQuota,omitempty"`

	// LimitRange configures the limit range.
	LimitRange LimitRange `json:"limitRange,omitempty"`

	// CentralAdmission defines what validating or mutating webhooks should be enforced within the cluster.
	CentralAdmission CentralAdmission `json:"centralAdmission,omitempty" product:"pro"`
}

func (p Policies) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(p))
}

type ResourceQuota struct {
	// Enabled enables the resource quota. "auto" means that if limitRange is enabled,
	// the resourceQuota will be enabled as well.
	Enabled StrBool `json:"enabled,omitempty" jsonschema:"oneof_type=string;boolean"`

	// Quota sets the quota options.
	Quota map[string]any `json:"quota,omitempty"`

	// ScopeSelector sets the resource quota scope selector.
	ScopeSelector map[string]any `json:"scopeSelector,omitempty"`

	// Scopes sets the resource quota scopes.
	Scopes []string `json:"scopes,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type LimitRange struct {
	// Enabled determines whether the limit range should be deployed by vCluster. "auto" means that if resourceQuota is enabled,
	// the limitRange will be enabled as well.
	Enabled StrBool `json:"enabled,omitempty" jsonschema:"oneof_type=string;boolean"`

	// Default sets the default limits for the limit range.
	Default map[string]any `json:"default,omitempty"`

	// DefaultRequest sets the default request options for the limit range.
	DefaultRequest map[string]any `json:"defaultRequest,omitempty"`

	// Max sets the max limits for the limit range.
	Max map[string]any `json:"max,omitempty"`

	// Min sets the min limits for the limit range.
	Min map[string]any `json:"min,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type NetworkPolicy struct {
	// Enabled determines whether the network policy should be deployed by vCluster.
	Enabled bool `json:"enabled,omitempty"`

	LabelsAndAnnotations `json:",inline"`

	// FallbackDNS sets the fallback DNS server to use if the cluster does not have a DNS server.
	FallbackDNS string `json:"fallbackDns,omitempty"`

	// ControlPlane defines control plane network policy rules.
	ControlPlane NetworkPolicyControlPlane `json:"controlPlane,omitempty"`

	// Workload defines workload network policy rules.
	Workload NetworkPolicyWorkload `json:"workload,omitempty"`
}

type NetworkPolicyControlPlane struct {
	// Ingress defines ingress rules for the cluster's control plane.
	Ingress []NetworkPolicyIngressRule `json:"ingress,omitempty"`

	// Egress defines egress rules for the cluster's control plane.
	Egress []NetworkPolicyEgressRule `json:"egress,omitempty"`
}

type NetworkPolicyWorkload struct {
	// PublicEgress configures public outgoing connections for the cluster's workloads.
	PublicEgress NetworkPolicyWorkloadPublicEgress `json:"publicEgress,omitempty"`

	// Ingress defines ingress rules for the cluster's workloads.
	Ingress []NetworkPolicyIngressRule `json:"ingress,omitempty"`

	// Egress defines egress rules for the cluster's workloads.
	Egress []NetworkPolicyEgressRule `json:"egress,omitempty"`
}

// NetworkPolicyIngressRule describes a particular set of traffic that is allowed to the pods
// matched by a NetworkPolicySpec's podSelector. The traffic must match both ports and from.
type NetworkPolicyIngressRule struct {
	// Ports lists the ports which should be made accessible on the pods selected for
	// this rule. Each item in this list is combined using a logical OR. If this field is
	// empty or missing, this rule matches all ports (traffic not restricted by port).
	// If this field is present and contains at least one item, then this rule allows
	// traffic only if the traffic matches at least one port in the list.
	// +optional
	// +listType=atomic
	Ports []NetworkPolicyPort `json:"ports,omitempty"`

	// From lists the sources which should be able to access the pods selected for this rule.
	// Items in this list are combined using a logical OR operation. If this field is
	// empty or missing, this rule matches all sources (traffic not restricted by
	// source). If this field is present and contains at least one item, this rule
	// allows traffic only if the traffic matches at least one item in the from list.
	// +optional
	// +listType=atomic
	From []NetworkPolicyPeer `json:"from,omitempty"`
}

// NetworkPolicyEgressRule describes a particular set of traffic that is allowed out of pods
// matched by a NetworkPolicySpec's podSelector. The traffic must match both ports and to.
// This type is beta-level in 1.8.
type NetworkPolicyEgressRule struct {
	// Ports lists the destination ports for outgoing traffic.
	// Each item in this list is combined using a logical OR. If this field is
	// empty or missing, this rule matches all ports (traffic not restricted by port).
	// If this field is present and contains at least one item, then this rule allows
	// traffic only if the traffic matches at least one port in the list.
	// +optional
	// +listType=atomic
	Ports []NetworkPolicyPort `json:"ports,omitempty"`

	// To lists the destinations for outgoing traffic of pods selected for this rule.
	// Items in this list are combined using a logical OR operation. If this field is
	// empty or missing, this rule matches all destinations (traffic not restricted by
	// destination). If this field is present and contains at least one item, this rule
	// allows traffic only if the traffic matches at least one item in the to list.
	// +optional
	// +listType=atomic
	To []NetworkPolicyPeer `json:"to,omitempty"`
}

// NetworkPolicyPort describes a port to allow traffic on.
type NetworkPolicyPort struct {
	// Protocol sets the protocol (TCP, UDP, or SCTP) which traffic must match.
	// If not specified, this field defaults to TCP.
	// +optional
	Protocol *string `json:"protocol,omitempty"`

	// Port sets the port on the given protocol. This can either be a numerical or named
	// port on a pod. If this field is not provided, this matches all port names and
	// numbers.
	// If present, only traffic on the specified protocol AND port will be matched.
	// +optional
	Port any `json:"port,omitempty"`

	// EndPort indicates that the range of ports from port to endPort if set, inclusive,
	// should be allowed by the policy. This field cannot be defined if the port field
	// is not defined or if the port field is defined as a named (string) port.
	// The endPort must be equal or greater than port.
	// +optional
	EndPort *int32 `json:"endPort,omitempty"`
}

// NetworkPolicyPeer describes a peer to allow traffic to/from. Only certain combinations of
// fields are allowed.
type NetworkPolicyPeer struct {
	// PodSelector sets a label selector which selects pods. This field follows standard label
	// selector semantics; if present but empty, it selects all pods.
	//
	// If namespaceSelector is also set, then the NetworkPolicyPeer as a whole selects
	// the pods matching podSelector in the Namespaces selected by NamespaceSelector.
	// Otherwise it selects the pods matching podSelector in the policy's own namespace.
	// +optional
	PodSelector *StandardLabelSelector `json:"podSelector,omitempty"`

	// NamespaceSelector selects namespaces using cluster-scoped labels. This field follows
	// standard label selector semantics; if present but empty, it selects all namespaces.
	//
	// If podSelector is also set, then the NetworkPolicyPeer as a whole selects
	// the pods matching podSelector in the namespaces selected by namespaceSelector.
	// Otherwise it selects all pods in the namespaces selected by namespaceSelector.
	// +optional
	NamespaceSelector *StandardLabelSelector `json:"namespaceSelector,omitempty"`

	// IPBlock defines policy on a particular IPBlock. If this field is set then
	// neither of the other fields can be.
	// +optional
	IPBlock *IPBlock `json:"ipBlock,omitempty"`
}

type NetworkPolicyWorkloadPublicEgress struct {
	// Enabled enables or disables the workload public egress.
	Enabled bool `json:"enabled,omitempty"`

	// CIDR defines the allowed workload public egress destination.
	// Valid examples are "0.0.0.0/0", "192.168.1.0/24" or "2001:db8::/64"
	CIDR string `json:"cidr,omitempty"`

	// Except lists the CIDRs that should not be included. Items outside the cidr range will be rejected.
	// Valid examples are "192.168.1.0/24" or "2001:db8::/64".
	// +optional
	Except []string `json:"except,omitempty"`
}

// OutgoingConnections defines public egress CIDRs for the legacy network policy config.
//
// Deprecated: Use Policies.NetworkPolicy.Workload.PublicEgress instead. This type is no longer used and will be removed.
type OutgoingConnections struct {
	// IPBlock describes a particular CIDR (Ex. "192.168.1.0/24","2001:db8::/64") that is allowed
	// to the pods matched by a NetworkPolicySpec's podSelector. The except entry describes CIDRs
	// that should not be included within this rule.
	IPBlock IPBlock `json:"ipBlock,omitempty"`
}

// IPBlock describes a particular CIDR (Ex. "192.168.1.0/24","2001:db8::/64") that is allowed
// to the pods matched by a NetworkPolicySpec's podSelector. The except entry describes CIDRs
// that should not be included within this rule.
type IPBlock struct {
	// CIDR defines the allowed workload public egress destination.
	// Valid examples are "0.0.0.0/0", "192.168.1.0/24" or "2001:db8::/64"
	CIDR string `json:"cidr,omitempty"`

	// Except lists the CIDRs that should not be included. Items outside the cidr range will be rejected.
	// Valid examples are "192.168.1.0/24" or "2001:db8::/64".
	// +optional
	Except []string `json:"except,omitempty"`
}

type CentralAdmission struct {
	// ValidatingWebhooks sets the validating webhooks that should be enforced in the cluster.
	ValidatingWebhooks []ValidatingWebhookConfiguration `json:"validatingWebhooks,omitempty"`

	// MutatingWebhooks sets the mutating webhooks that should be enforced in the cluster.
	MutatingWebhooks []MutatingWebhookConfiguration `json:"mutatingWebhooks,omitempty"`
}

type MutatingWebhookConfiguration struct {
	// Kind sets a string value representing the REST resource this object represents.
	// Servers may infer this from the endpoint the client submits requests to.
	Kind string `json:"kind,omitempty"`

	// APIVersion defines the versioned schema of this representation of an object.
	// Servers should convert recognized schemas to the latest internal value, and
	// may reject unrecognized values.
	APIVersion string `json:"apiVersion,omitempty"`

	// Metadata sets standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	Metadata ObjectMeta `json:"metadata,omitempty"`

	// Webhooks lists the webhooks and the affected resources and operations.
	Webhooks []MutatingWebhook `json:"webhooks,omitempty"`
}

type MutatingWebhook struct {
	// ReinvocationPolicy indicates whether this webhook should be called multiple times as part of a single admission evaluation.
	// Allowed values are "Never" and "IfNeeded".
	ReinvocationPolicy *string `protobuf:"bytes,10,opt,name=reinvocationPolicy,casttype=ReinvocationPolicyType" json:"reinvocationPolicy,omitempty"`

	ValidatingWebhook `json:",inline"`
}

type ValidatingWebhookConfiguration struct {
	// Kind sets a string value representing the REST resource this object represents.
	// Servers may infer this from the endpoint the client submits requests to.
	Kind string `json:"kind,omitempty"`

	// APIVersion defines the versioned schema of this representation of an object.
	// Servers should convert recognized schemas to the latest internal value, and
	// may reject unrecognized values.
	APIVersion string `json:"apiVersion,omitempty"`

	// Metadata sets standard object metadata; More info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#metadata.
	Metadata ObjectMeta `json:"metadata,omitempty"`

	// Webhooks sets the list of webhooks and the affected resources and operations.
	Webhooks []ValidatingWebhook `json:"webhooks,omitempty"`
}

type ValidatingWebhook struct {
	// Name sets the name of the admission webhook.
	// Name should be fully qualified, e.g., imagepolicy.kubernetes.io, where
	// "imagepolicy" is the name of the webhook, and kubernetes.io is the name
	// of the organization.
	Name string `json:"name"`

	// ClientConfig defines how to communicate with the hook.
	ClientConfig ValidatingWebhookClientConfig `json:"clientConfig"`

	// Rules describes what operations on what resources/subresources the webhook cares about.
	// The webhook cares about an operation if it matches _any_ Rule.
	Rules []any `json:"rules,omitempty"`

	// FailurePolicy defines how unrecognized errors from the admission endpoint are handled -
	// allowed values are Ignore or Fail. Defaults to Fail.
	FailurePolicy *string `json:"failurePolicy,omitempty"`

	// MatchPolicy defines how the "rules" list is used to match incoming requests.
	// Allowed values are "Exact" or "Equivalent".
	MatchPolicy *string `json:"matchPolicy,omitempty"`

	// NamespaceSelector decides whether to run the webhook on an object based
	// on whether the namespace for that object matches the selector. If the
	// object itself is a namespace, the matching is performed on
	// object.metadata.labels. If the object is another cluster scoped resource,
	// it never skips the webhook.
	NamespaceSelector any `json:"namespaceSelector,omitempty"`

	// ObjectSelector decides whether to run the webhook based on if the
	// object has matching labels. objectSelector is evaluated against both
	// the oldObject and newObject that would be sent to the webhook, and
	// is considered to match if either object matches the selector.
	ObjectSelector any `json:"objectSelector,omitempty"`

	// SideEffects states whether this webhook has side effects.
	SideEffects *string `json:"sideEffects"`

	// TimeoutSeconds specifies the timeout for this webhook.
	TimeoutSeconds *int32 `json:"timeoutSeconds,omitempty"`

	// AdmissionReviewVersions sets an ordered list of preferred `AdmissionReview`
	// versions the Webhook expects.
	AdmissionReviewVersions []string `json:"admissionReviewVersions"`

	// MatchConditions sets a list of conditions that must be met for a request to be sent to this
	// webhook. Match conditions filter requests that have already been matched by the rules,
	// namespaceSelector, and objectSelector. An empty list of matchConditions matches all requests.
	// There are a maximum of 64 match conditions allowed.
	MatchConditions []any `json:"matchConditions,omitempty"`
}

// ValidatingWebhookClientConfig contains the information to make a TLS
// connection with the webhook.
type ValidatingWebhookClientConfig struct {
	// URL gives the location of the webhook, in standard URL form
	// (`scheme://host:port/path`). Exactly one of `url` or `service`
	// must be specified.
	URL *string `json:"url,omitempty"`

	// Service references the service for this webhook. Either
	// `service` or `url` must be specified.
	//
	// If the webhook is running within the cluster, then you should use `service`.
	Service *ValidatingWebhookServiceReference `json:"service,omitempty"`

	// CABundle sets a PEM encoded CA bundle which will be used to validate the webhook's server certificate.
	// If unspecified, system trust roots on the apiserver are used.
	CABundle []byte `json:"caBundle,omitempty"`
}

type ValidatingWebhookServiceReference struct {
	// Namespace sets the namespace of the service.
	Namespace string `json:"namespace"`

	// Name sets the name of the service.
	Name string `json:"name"`

	// Path sets an optional URL path which will be sent in any request to
	// this service.
	Path *string `json:"path,omitempty"`

	// Port sets the port on the service that hosts the webhook, if specified.
	// Default to 443 for backward compatibility.
	// `port` should be a valid port number (1-65535, inclusive).
	Port *int32 `json:"port,omitempty"`
}

type ObjectMeta struct {
	// Name sets the name, which must be unique within a namespace. Is required when creating resources, although
	// some resources may allow a client to request the generation of an appropriate name
	// automatically. Name is primarily intended for creation idempotence and configuration
	// definition.
	Name string `json:"name,omitempty"`

	// Labels sets a map of string keys and values that can be used to organize and categorize
	// (scope and select) objects. May match selectors of replication controllers
	// and services.
	Labels map[string]string `json:"labels,omitempty"`

	// Annotations sets an unstructured key value map stored with a resource that may be
	// set by external tools to store and retrieve arbitrary metadata.
	Annotations map[string]string `json:"annotations,omitempty"`
}

type RBAC struct {
	// Role configures the Role vCluster creates in its control plane namespace (a ClusterRole when sync.toHost.namespaces is enabled).
	Role RBACRole `json:"role,omitempty"`

	// ClusterRole configures the ClusterRole vCluster creates in the control plane cluster for its own service account.
	ClusterRole RBACClusterRole `json:"clusterRole,omitempty"`

	// EnableVolumeSnapshotRules enables all required volume snapshot rules in the Role and
	// ClusterRole.
	EnableVolumeSnapshotRules EnableAutoSwitch `json:"enableVolumeSnapshotRules,omitempty"`
}

type RBACClusterRole struct {
	// Enabled enables or disables the cluster role. If auto, vCluster automatically determines whether the cluster requires a cluster role.
	Enabled StrBool `json:"enabled,omitempty" jsonschema:"oneof_type=string;boolean"`

	// ExtraRules adds rules to the cluster role.
	ExtraRules []map[string]any `json:"extraRules,omitempty"`

	// OverwriteRules overwrites the cluster role rules completely.
	OverwriteRules []map[string]any `json:"overwriteRules,omitempty"`
}

type RBACRole struct {
	// Enabled enables or disables the role.
	Enabled bool `json:"enabled,omitempty"`

	// ExtraRules adds rules to the role.
	ExtraRules []map[string]any `json:"extraRules,omitempty"`

	// OverwriteRules overwrites the role rules completely.
	OverwriteRules []map[string]any `json:"overwriteRules,omitempty"`
}

type Telemetry struct {
	// Enabled enables telemetry for the cluster's control plane.
	Enabled bool `json:"enabled,omitempty"`

	// InstanceCreator sets the tool that created the cluster, reported as the creation method in telemetry.
	InstanceCreator string `json:"instanceCreator,omitempty"`

	// MachineID sets the hashed ID of the machine and user that created the cluster, reported in telemetry.
	MachineID string `json:"machineID,omitempty"`

	// PlatformUserID sets the vCluster Platform user that created the cluster, reported in telemetry.
	PlatformUserID string `json:"platformUserID,omitempty"`

	// PlatformInstanceID sets the ID of the vCluster Platform instance that manages the cluster, reported in telemetry.
	PlatformInstanceID string `json:"platformInstanceID,omitempty"`
}

type Experimental struct {
	// Deploy configures manifests and Helm charts to deploy within the control plane cluster or the cluster.
	Deploy ExperimentalDeploy `json:"deploy,omitempty"`

	// SyncSettings configures advanced settings for the syncer controller.
	SyncSettings ExperimentalSyncSettings `json:"syncSettings,omitempty"`

	// VirtualClusterKubeConfig overrides distro specifics and specifies where vCluster will find the required certificates and vCluster config.
	//
	// Deprecated: Removed in 0.29.0.
	VirtualClusterKubeConfig VirtualClusterKubeConfig `json:"virtualClusterKubeConfig,omitempty"`

	// DenyProxyRequests denies certain requests in the vCluster proxy.
	DenyProxyRequests []DenyRule `json:"denyProxyRequests,omitempty" product:"pro"`

	// Proxy enables cluster-to-cluster proxying of resources.
	Proxy Proxy `json:"proxy,omitempty"`

	// Docker configures Docker related settings when deploying a cluster using Docker.
	Docker ExperimentalDocker `json:"docker,omitempty"`

	// NodeMonitors defines service monitor templates. For each entry, vCluster creates a service monitor per node that matches its node selector.
	NodeMonitors []ExperimentalNodeMonitor `json:"nodeMonitors,omitempty"`
}

func (e Experimental) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(e))
}

type ExperimentalNodeMonitor struct {
	// Name sets the name of the monitor. It will be suffixed with the node name.
	Name string `json:"name,omitempty"`

	// NodeSelector defines the node selector for the service monitor.
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// Endpoints sets a list of endpoints to add to the service monitor. By default, vCluster will relabel the node and instance label to the node name.
	Endpoints []ExperimentalNodeServiceMonitorEndpoint `json:"endpoints,omitempty"`

	// Spec configures extra service monitor options that will be merged into the spec.
	Spec map[string]any `json:"spec,omitempty"`

	LabelsAndAnnotations `json:",inline"`
}

type ExperimentalNodeServiceMonitorEndpoint struct {
	// Path sets the kubelet path of the endpoint. vCluster will prepend /api/v1/nodes/NODE_NAME to the path.
	Path string `json:"path,omitempty"`

	// Params configures extra parameters to add to the endpoint.
	Params map[string][]string `json:"params,omitempty"`

	// ExtraRelabelings configures extra relabelings to add to the endpoint. By default, vCluster will relabel the node and instance label to the node name.
	ExtraRelabelings []map[string]any `json:"extraRelabelings,omitempty"`

	// MetricsRelabelings configures extra metrics relabelings to add to the endpoint.
	MetricsRelabelings []map[string]any `json:"metricsRelabelings,omitempty"`

	// Interval sets the interval at which to scrape the endpoint.
	Interval string `json:"interval,omitempty"`

	// ScrapeTimeout sets the timeout for the scrape of the endpoint.
	ScrapeTimeout string `json:"scrapeTimeout,omitempty"`
}

type ExperimentalSyncSettings struct {
	// SetOwner determines whether vCluster should set an owner reference on the synced objects to the vCluster service. This allows for easy garbage collection.
	SetOwner bool `json:"setOwner,omitempty"`

	// HostMetricsBindAddress sets the bind address for the local manager.
	HostMetricsBindAddress string `json:"hostMetricsBindAddress,omitempty"`

	// VirtualMetricsBindAddress sets the bind address for the virtual manager.
	VirtualMetricsBindAddress string `json:"virtualMetricsBindAddress,omitempty"`
}

func (e ExperimentalSyncSettings) JSONSchemaExtend(base *jsonschema.Schema) {
	addProToJSONSchema(base, reflect.TypeOf(e))
}

type ExperimentalDocker struct {
	ExperimentalDockerContainer `json:",inline"`

	// Enabled indicates whether the cluster was deployed using Docker. This is automatically set by vCluster and should not be set by the user.
	Enabled bool `json:"enabled,omitempty"`

	// Network defines the network to use for the cluster. If not specified, a network will be created for the cluster.
	Network string `json:"network,omitempty"`

	// Nodes defines the nodes of the cluster.
	Nodes []ExperimentalDockerNode `json:"nodes,omitempty"`

	// RegistryProxy configures whether docker images should be pulled from the host docker daemon. This prevents pulling images again and allows to
	// use purely local images. Only works if containerd image storage is used. For more information, see https://docs.docker.com/engine/storage/containerd.
	RegistryProxy EnableSwitch `json:"registryProxy,omitempty"`

	// LoadBalancer configures whether vCluster should configure load balancer services inside the cluster. This might require
	// sudo access on the control plane cluster for docker desktop or rancher desktop on macos.
	LoadBalancer ExperimentalDockerLoadBalancer `json:"loadBalancer,omitempty"`
}

type ExperimentalDockerLoadBalancer struct {
	EnableSwitch `json:",inline"`

	// ForwardPorts determines whether the load balancer ips should be made available locally
	// via port forwarding. This will be only done if necessary for example on macos when using docker desktop.
	ForwardPorts bool `json:"forwardPorts,omitempty"`
}

type ExperimentalDockerNode struct {
	ExperimentalDockerContainer `json:",inline"`

	// Name defines the name of the node. If not specified, a random name will be generated.
	Name string `json:"name,omitempty"`
}

type ExperimentalDockerContainer struct {
	// Image defines the image to use for the container. Defaults to ghcr.io/loft-sh/vm-container.
	Image string `json:"image,omitempty"`

	// Ports defines extra port mappings to be added to the container.
	Ports []string `json:"ports,omitempty"`

	// Volumes defines extra volumes to be added to the container.
	Volumes []string `json:"volumes,omitempty"`

	// Env defines extra environment variables to be added to the container. Use key=value.
	Env []string `json:"env,omitempty"`

	// Args defines extra arguments to be added to the docker run command of the container.
	Args []string `json:"args,omitempty"`
}

type ExperimentalDeploy struct {
	// Host defines what manifests to deploy into the control plane cluster.
	Host ExperimentalDeployHost `json:"host,omitempty"`

	// VCluster defines what manifests and charts to deploy into the cluster.
	VCluster ExperimentalDeployVCluster `json:"vcluster,omitempty"`
}

type ExperimentalDeployHost struct {
	// Manifests sets raw Kubernetes manifests that should get applied within the control plane cluster.
	Manifests string `json:"manifests,omitempty"`

	// ManifestsTemplate sets a Kubernetes manifest template that will be rendered with vCluster values before applying it within the control plane cluster.
	ManifestsTemplate string `json:"manifestsTemplate,omitempty"`
}

type ExperimentalDeployVCluster struct {
	// Manifests sets raw Kubernetes manifests that should get applied within the cluster.
	Manifests string `json:"manifests,omitempty"`

	// ManifestsTemplate sets a Kubernetes manifest template that will be rendered with vCluster values before applying it within the cluster.
	ManifestsTemplate string `json:"manifestsTemplate,omitempty"`

	// Helm sets Helm charts that should get deployed into the cluster.
	Helm []ExperimentalDeployHelm `json:"helm,omitempty"`
}

type ExperimentalDeployHelm struct {
	// Chart defines what chart should get deployed.
	Chart ExperimentalDeployHelmChart `json:"chart,omitempty"`

	// Release defines what release should get deployed.
	Release ExperimentalDeployHelmRelease `json:"release,omitempty"`

	// Values defines what values should get used.
	Values string `json:"values,omitempty"`

	// Timeout defines the timeout for Helm.
	Timeout string `json:"timeout,omitempty"`

	// Bundle allows compressing the Helm chart and specifying this instead of an online chart.
	Bundle string `json:"bundle,omitempty"`
}

type ExperimentalDeployHelmRelease struct {
	// Name sets the name of the release.
	Name string `json:"name,omitempty"`

	// Namespace sets the namespace of the release.
	Namespace string `json:"namespace,omitempty"`
}

type ExperimentalDeployHelmChart struct {
	// Name sets the name of the chart to deploy.
	Name string `json:"name,omitempty"`

	// Repo sets the chart repository URL, which can also be an OCI registry prefixed with oci://. Required unless bundle is set.
	Repo string `json:"repo,omitempty"`

	// Insecure determines whether TLS verification is skipped when pulling the chart.
	Insecure bool `json:"insecure,omitempty"`

	// Version sets the version of the chart to deploy.
	Version string `json:"version,omitempty"`

	// Username sets the username used to log in to the chart registry.
	Username string `json:"username,omitempty"`

	// Password sets the password used to log in to the chart registry.
	Password string `json:"password,omitempty"`
}

// PlatformConfig is a type alias for the imported vclusterconfig.Platform type.
// This is kept for backwards compatibility with code that uses PlatformConfig.
//
// Deprecated: Use vclusterconfig.Platform directly.
type PlatformConfig = vclusterconfig.Platform

// PlatformAPIKey is a type alias for the imported vclusterconfig.PlatformAPIKey type.
//
// Deprecated: Use vclusterconfig.PlatformAPIKey directly.
type PlatformAPIKey = vclusterconfig.PlatformAPIKey

type DenyRule struct {
	// Name sets the name of the check.
	Name string `json:"name,omitempty"`

	// Namespaces describes a list of namespaces that will be affected by the check.
	// An empty list means that all namespaces will be affected.
	// In case of ClusterScoped rules, only the Namespace resource is affected.
	Namespaces []string `json:"namespaces,omitempty"`

	// Rules describes on which verbs and on what resources/subresources the webhook is enforced.
	// The webhook is enforced if it matches any Rule.
	// The version of the request must match the rule version exactly. Equivalent matching is not supported.
	Rules []RuleWithVerbs `json:"rules,omitempty"`

	// ExcludedUsers describes a list of users for which the checks will be skipped.
	// Impersonation attempts on these users will still be subjected to the checks.
	ExcludedUsers []string `json:"excludedUsers,omitempty"`
}

type RuleWithVerbs struct {
	// APIGroups sets the API groups the resources belong to. '*' is all groups.
	APIGroups []string `protobuf:"bytes,1,rep,name=apiGroups" json:"apiGroups,omitempty"`

	// APIVersions sets the API versions the resources belong to. '*' is all versions.
	APIVersions []string `protobuf:"bytes,2,rep,name=apiVersions" json:"apiVersions,omitempty"`

	// Resources sets the list of resources this rule applies to.
	Resources []string `protobuf:"bytes,3,rep,name=resources" json:"resources,omitempty"`

	// Scope specifies the scope of this rule.
	Scope *string `protobuf:"bytes,4,rep,name=scope" json:"scope,omitempty"`

	// Verbs sets the kube verb associated with the request for API requests, not the http verb. This includes things like list and watch.
	// For non-resource requests, this is the lowercase http verb.
	// If '*' is present, the length of the slice must be one.
	Verbs []string `json:"operations,omitempty"`
}

// PodDNSConfig defines the DNS parameters of a pod in addition to
// those generated from DNSPolicy.
type PodDNSConfig struct {
	// Nameservers sets a list of DNS name server IP addresses.
	// This will be appended to the base nameservers generated from DNSPolicy.
	// Duplicated nameservers will be removed.
	// +optional
	// +listType=atomic
	Nameservers []string `protobuf:"bytes,1,rep,name=nameservers" json:"nameservers,omitempty"`
	// Searches sets a list of DNS search domains for host-name lookup.
	// This will be appended to the base search paths generated from DNSPolicy.
	// Duplicated search paths will be removed.
	// +optional
	// +listType=atomic
	Searches []string `protobuf:"bytes,2,rep,name=searches" json:"searches,omitempty"`
	// Options sets a list of DNS resolver options.
	// This will be merged with the base options generated from DNSPolicy.
	// Duplicated entries will be removed. Resolution options given in Options
	// will override those that appear in the base DNSPolicy.
	// +optional
	// +listType=atomic
	Options []PodDNSConfigOption `protobuf:"bytes,3,rep,name=options" json:"options,omitempty"`
}

// PodDNSConfigOption defines DNS resolver options of a pod.
type PodDNSConfigOption struct {
	// Name sets the name of the DNS resolver option. Required.
	Name string `protobuf:"bytes,1,opt,name=name" json:"name,omitempty"`
	// Value sets the value of the DNS resolver option.
	// +optional
	Value *string `protobuf:"bytes,2,opt,name=value" json:"value,omitempty"`
}

// DNSPolicy defines how a pod's DNS will be configured.
// +enum
type DNSPolicy string

const (
	// DNSClusterFirstWithHostNet indicates that the pod should use cluster DNS
	// first, if it is available, then fall back on the default
	// (as determined by kubelet) DNS settings.
	DNSClusterFirstWithHostNet DNSPolicy = "ClusterFirstWithHostNet"

	// DNSClusterFirst indicates that the pod should use cluster DNS
	// first unless hostNetwork is true, if it is available, then
	// fall back on the default (as determined by kubelet) DNS settings.
	DNSClusterFirst DNSPolicy = "ClusterFirst"

	// DNSDefault indicates that the pod should use the default (as
	// determined by kubelet) DNS settings.
	DNSDefault DNSPolicy = "Default"

	// DNSNone indicates that the pod should use empty DNS settings. DNS
	// parameters such as nameservers and search paths should be defined via
	// DNSConfig.
	DNSNone DNSPolicy = "None"
)

// addProToJSONSchema looks for fields with the `product:"pro"` tag and adds the pro tag to the central field.
// Requires `json:""` tag to be set as well.
func addProToJSONSchema(base *jsonschema.Schema, t reflect.Type) {
	proFields := []string{}
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("product")
		jsonName := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if tag == "" {
			continue
		}

		proFields = append(proFields, jsonName)
	}
	if len(proFields) == 0 {
		return
	}
	for _, field := range proFields {
		central, ok := base.Properties.Get(field)
		if !ok {
			continue
		}
		if central.Extras == nil {
			central.Extras = map[string]any{}
		}
		central.Extras["pro"] = true
	}
}

// SleepMode holds configuration for native/workload only sleep mode.
type SleepMode struct {
	// Enabled toggles the sleep mode functionality, allowing for disabling sleep mode without removing other config.
	Enabled bool `json:"enabled,omitempty"`
	// TimeZone sets the timezone a sleep schedule should run against, defaulting to UTC if unset.
	TimeZone string `json:"timeZone,omitempty"`
	// AutoSleep configures autoSleep details.
	AutoSleep SleepModeAutoSleep `json:"autoSleep,omitempty"`
	// AutoWakeup configures waking the cluster on a schedule rather than waiting for some activity.
	AutoWakeup AutoWakeup `json:"autoWakeup,omitempty"`
}

// SleepModeAutoSleep holds configuration for allowing a cluster to sleep its workloads
// automatically.
type SleepModeAutoSleep struct {
	// AfterInactivity sets how long a cluster can be idle before workloads are automatically put to sleep.
	AfterInactivity Duration `json:"afterInactivity,omitempty"`

	// Schedule sets a cron schedule for when to sleep workloads.
	Schedule string `json:"schedule,omitempty"`

	// Exclude configures labels that, if present, will prevent a workload from going to sleep.
	Exclude AutoSleepExclusion `json:"exclude,omitempty"`
}

// Duration allows for automatic Marshalling from strings like "1m" to a time.Duration.
type Duration string

// MarshalJSON implements Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) {
	dur, err := time.ParseDuration(string(d))
	if err != nil {
		return nil, err
	}
	return json.Marshal(dur.String())
}

// UnmarshalJSON implements Marshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}

	sval, ok := v.(string)
	if !ok {
		return errors.New("invalid duration")
	}

	_, err := time.ParseDuration(sval)
	if err != nil {
		return err
	}
	*d = Duration(sval)
	return nil
}

// AutoWakeup holds the cron schedule to wake workloads automatically.
type AutoWakeup struct {
	// Schedule sets a cron schedule for when to wake workloads.
	Schedule string `json:"schedule,omitempty"`
}

// AutoSleepExclusion holds conifiguration for excluding workloads from sleeping by label(s).
type AutoSleepExclusion struct {
	// Selector configures the labels that, if present on a workload, prevent it from going to sleep.
	Selector LabelSelector `json:"selector,omitempty"`
}

// Logging holds the logging configuration.
type Logging struct {
	// Encoding specifies the format of vCluster logs, it can either be json or console.
	Encoding string `json:"encoding,omitempty"`
	// File configures additive file logging for the cluster's control plane.
	File LoggingFile `json:"file,omitempty"`
}

// LoggingFile holds the file logging configuration.
type LoggingFile struct {
	// Enabled controls whether vCluster logs are also written to a file.
	// The path is fixed at /var/log/vcluster/vcluster.log,
	// and its directory is backed by the vcluster-logs volume,
	// which sidecarContainers can mount to read the logs.
	// Log rotation keeps a 100Mi active file plus five uncompressed backups,
	// so the volume never grows beyond roughly 600Mi.
	Enabled bool `json:"enabled,omitempty"`
}
