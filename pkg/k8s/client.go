package k8s

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	coordinationv1client "k8s.io/client-go/kubernetes/typed/coordination/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type client struct {
	CoreV1 corev1client.CoreV1Interface
	// Coordination serves the release Lease; nil disables locking (tests
	// of other behaviour only).
	Coordination coordinationv1client.CoordinationV1Interface
	Discovery    discovery.DiscoveryInterface
	Dynamic      dynamic.Interface
	Config       *rest.Config
	Namespace    string
	gvrCache     map[string]*resourceInfo
	// now is the clock for Lease times; nil means time.Now.
	now func() time.Time
	// holder identifies this ct process in Leases; empty means generated.
	holder string
}

type resourceInfo struct {
	GVR        schema.GroupVersionResource
	Namespaced bool
}

func newClient(kubeContext, namespace string) (*client, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	configOverrides := &clientcmd.ConfigOverrides{}
	if kubeContext != "" {
		configOverrides.CurrentContext = kubeContext
	}

	kubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, configOverrides)

	config, err := kubeConfig.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}

	if namespace == "" {
		rawConfig, err := kubeConfig.RawConfig()
		if err != nil {
			return nil, fmt.Errorf("loading raw kubeconfig: %w", err)
		}
		ctx := rawConfig.CurrentContext
		if kubeContext != "" {
			ctx = kubeContext
		}
		if c, ok := rawConfig.Contexts[ctx]; ok && c.Namespace != "" {
			namespace = c.Namespace
		} else {
			namespace = "default"
		}
	}

	coreClient, err := corev1client.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("creating core/v1 client: %w", err)
	}

	discoveryClient, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("creating discovery client: %w", err)
	}

	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}

	coordinationClient, err := coordinationv1client.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("creating coordination/v1 client: %w", err)
	}

	return &client{
		CoreV1:       coreClient,
		Coordination: coordinationClient,
		Discovery:    discoveryClient,
		Dynamic:      dynamicClient,
		Config:       config,
		Namespace:    namespace,
		gvrCache:     make(map[string]*resourceInfo),
	}, nil
}

// newClientFromInterfaces creates a client from pre-built interfaces (for testing).
func newClientFromInterfaces(coreV1 corev1client.CoreV1Interface, disc discovery.DiscoveryInterface, dyn dynamic.Interface, namespace string) *client {
	return &client{
		CoreV1:    coreV1,
		Discovery: disc,
		Dynamic:   dyn,
		Namespace: namespace,
		gvrCache:  make(map[string]*resourceInfo),
	}
}
