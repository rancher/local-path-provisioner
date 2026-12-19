package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	resizeController "github.com/kubernetes-csi/external-resizer/pkg/controller"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
	"github.com/urfave/cli/v3"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"

	pvController "sigs.k8s.io/sig-storage-lib-external-provisioner/v11/controller"
)

var (
	VERSION                          = "0.0.1"
	FlagConfigFile                   = "config"
	FlagProvisionerName              = "provisioner-name"
	EnvProvisionerName               = "PROVISIONER_NAME"
	DefaultProvisionerName           = "rancher.io/local-path"
	DefaultResizerName               = "rancher.io/local-path-resizer"
	FlagNamespace                    = "namespace"
	EnvNamespace                     = "POD_NAMESPACE"
	DefaultNamespace                 = "local-path-storage"
	FlagHelperImage                  = "helper-image"
	EnvHelperImage                   = "HELPER_IMAGE"
	DefaultHelperImage               = "rancher/library-busybox:1.32.1"
	FlagServiceAccountName           = "service-account-name"
	DefaultServiceAccount            = "local-path-provisioner-service-account"
	EnvServiceAccountName            = "SERVICE_ACCOUNT_NAME"
	FlagKubeconfig                   = "kubeconfig"
	DefaultConfigFileKey             = "config.json"
	DefaultConfigMapName             = "local-path-config"
	FlagConfigMapName                = "configmap-name"
	FlagHelperPodFile                = "helper-pod-file"
	DefaultHelperPodFile             = "helperPod.yaml"
	FlagWorkerThreads                = "worker-threads"
	DefaultWorkerThreads             = pvController.DefaultThreadiness
	FlagProvisioningRetryCount       = "provisioning-retry-count"
	DefaultProvisioningRetryCount    = pvController.DefaultFailedProvisionThreshold
	FlagDeletionRetryCount           = "deletion-retry-count"
	DefaultDeletionRetryCount        = pvController.DefaultFailedDeleteThreshold
	FlagAllowUnsafeHelperPodTemplate = "allow-unsafe-helper-pod-template"
	EnvConfigMountPath               = "CONFIG_MOUNT_PATH"
	EnvAllowUnsafeHelperPodTemplate  = "ALLOW_UNSAFE_HELPER_POD_TEMPLATE"
	FlagKubeClientBurst              = "kube-client-burst"
	FlagKubeClientQPS                = "kube-client-qps"
	FlagHealthPort                   = "health-port"
	EnvHealthPort                    = "HEALTH_PORT"
	DefaultHealthPort                = 8080
)

func cmdNotFound(_ context.Context, _ *cli.Command, command string) {
	panic(fmt.Errorf("unrecognized command: %s", command))
}

func onUsageError(_ context.Context, _ *cli.Command, err error, _ bool) error {
	panic(errors.Wrap(err, "Usage error, please check your command"))
}

func RegisterShutdownChannel(cancelFn context.CancelFunc) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigs
		klog.Infof("Receive %v to exit", sig)
		cancelFn()
	}()
}

func StartCmd() *cli.Command {
	return &cli.Command{
		Name: "start",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:  FlagConfigFile,
				Usage: "Required. Provisioner configuration file.",
				Value: "",
			},
			&cli.StringFlag{
				Name:    FlagProvisionerName,
				Usage:   "Required. Specify Provisioner name.",
				Sources: cli.EnvVars(EnvProvisionerName),
				Value:   DefaultProvisionerName,
			},
			&cli.StringFlag{
				Name:    FlagNamespace,
				Usage:   "Required. The namespace that Provisioner is running in",
				Sources: cli.EnvVars(EnvNamespace),
				Value:   DefaultNamespace,
			},
			&cli.StringFlag{
				Name:    FlagHelperImage,
				Usage:   "Required. The helper image used for create/delete directories on the host",
				Sources: cli.EnvVars(EnvHelperImage),
				Value:   DefaultHelperImage,
			},
			&cli.StringFlag{
				Name:  FlagKubeconfig,
				Usage: "Paths to a kubeconfig. Only required when it is out-of-cluster.",
				Value: "",
			},
			&cli.StringFlag{
				Name:  FlagConfigMapName,
				Usage: "Required. Specify configmap name.",
				Value: DefaultConfigMapName,
			},
			&cli.StringFlag{
				Name:    FlagServiceAccountName,
				Usage:   "Required. The ServiceAccountName for deployment",
				Sources: cli.EnvVars(EnvServiceAccountName),
				Value:   DefaultServiceAccount,
			},
			&cli.StringFlag{
				Name:  FlagHelperPodFile,
				Usage: "Paths to the Helper pod yaml file",
				Value: "",
			},
			&cli.IntFlag{
				Name:  FlagWorkerThreads,
				Usage: "Number of provisioner worker threads.",
				Value: DefaultWorkerThreads,
			},
			&cli.IntFlag{
				Name:  FlagProvisioningRetryCount,
				Usage: "Number of retries of failed volume provisioning. 0 means retry indefinitely.",
				Value: DefaultProvisioningRetryCount,
			},
			&cli.IntFlag{
				Name:  FlagDeletionRetryCount,
				Usage: "Number of retries of failed volume deletion. 0 means retry indefinitely.",
				Value: DefaultDeletionRetryCount,
			},
			&cli.BoolFlag{
				Name:    FlagAllowUnsafeHelperPodTemplate,
				Usage:   "Allow helper pod templates to set unsafe pod fields such as securityContext or custom volumes.",
				Sources: cli.EnvVars(EnvAllowUnsafeHelperPodTemplate),
			},
			&cli.IntFlag{
				Name:  FlagKubeClientBurst,
				Usage: "Burst value for kubernetes client.",
				Value: rest.DefaultBurst,
			},
			&cli.FloatFlag{
				Name:  FlagKubeClientQPS,
				Usage: "QPS value for kubernetes client.",
				Value: float64(rest.DefaultQPS),
			},
			&cli.IntFlag{
				Name:    FlagHealthPort,
				Usage:   "Port for the health server to serve on",
				Sources: cli.EnvVars(EnvHealthPort),
				Value:   DefaultHealthPort,
			},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			if err := startDaemon(c); err != nil {
				logrus.Fatalf("Error starting daemon: %v", err)
			}
			return nil
		},
	}
}

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	return os.Getenv("USERPROFILE") // windows
}

func loadConfig(kubeconfig string) (*rest.Config, error) {
	if len(kubeconfig) > 0 {
		return clientcmd.BuildConfigFromFlags("", kubeconfig)
	}

	kubeconfigPath := os.Getenv(clientcmd.RecommendedConfigPathEnvVar)
	if len(kubeconfigPath) > 0 {
		envVarFiles := filepath.SplitList(kubeconfigPath)
		for _, f := range envVarFiles {
			if _, err := os.Stat(f); err == nil {
				return clientcmd.BuildConfigFromFlags("", f)
			}
		}
	}

	if c, err := rest.InClusterConfig(); err == nil {
		return c, nil
	}

	kubeconfig = filepath.Join(homeDir(), clientcmd.RecommendedHomeDir, clientcmd.RecommendedFileName)
	return clientcmd.BuildConfigFromFlags("", kubeconfig)
}

func findConfigFileFromConfigMap(kubeClient clientset.Interface, namespace, configMapName, key string) (string, error) {
	cm, err := kubeClient.CoreV1().ConfigMaps(namespace).Get(context.TODO(), configMapName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	value, ok := cm.Data[key]
	if !ok {
		return "", fmt.Errorf("%v is not exist in local-path-config ConfigMap", key)
	}
	return value, nil
}

func startDaemon(c *cli.Command) error {
	ctx, cancelFn := context.WithCancel(context.TODO())
	RegisterShutdownChannel(cancelFn)

	config, err := loadConfig(c.String(FlagKubeconfig))
	if err != nil {
		return errors.Wrap(err, "unable to get client config")
	}
	config.Burst = c.Int(FlagKubeClientBurst)
	config.QPS = float32(c.Float(FlagKubeClientQPS))

	kubeClient, err := clientset.NewForConfig(config)
	if err != nil {
		return errors.Wrap(err, "unable to get k8s client")
	}

	provisionerName := c.String(FlagProvisionerName)
	if provisionerName == "" {
		return fmt.Errorf("invalid empty flag %v", FlagProvisionerName)
	}
	namespace := c.String(FlagNamespace)
	if namespace == "" {
		return fmt.Errorf("invalid empty flag %v", FlagNamespace)
	}
	configMapName := c.String(FlagConfigMapName)
	if configMapName == "" {
		return fmt.Errorf("invalid empty flag %v", FlagConfigMapName)
	}

	healthPort := c.Int(FlagHealthPort)
	startHealthServer(ctx, healthPort, kubeClient, namespace)
	configFile := c.String(FlagConfigFile)
	if configFile == "" {
		configFile, err = findConfigFileFromConfigMap(kubeClient, namespace, configMapName, DefaultConfigFileKey)
		if err != nil {
			return fmt.Errorf("invalid empty flag %v and it also does not exist at ConfigMap %v/%v with err: %v", FlagConfigFile, namespace, configMapName, err)
		}
	}
	helperImage := c.String(FlagHelperImage)
	if helperImage == "" {
		return fmt.Errorf("invalid empty flag %v", FlagHelperImage)
	}

	serviceAccountName := c.String(FlagServiceAccountName)
	if serviceAccountName == "" {
		return fmt.Errorf("invalid empty flag %v", FlagServiceAccountName)
	}

	// if helper pod file is not specified, then find the helper pod by configmap with key = helperPod.yaml
	// if helper pod file is specified with flag FlagHelperPodFile, then load the file
	helperPodFile := c.String(FlagHelperPodFile)
	helperPodYaml := ""
	if helperPodFile == "" {
		helperPodYaml, err = findConfigFileFromConfigMap(kubeClient, namespace, configMapName, DefaultHelperPodFile)
		if err != nil {
			return fmt.Errorf("invalid empty flag %v and it also does not exist at ConfigMap %v/%v with err: %v", FlagHelperPodFile, namespace, configMapName, err)
		}
	} else {
		helperPodYaml, err = loadFile(helperPodFile)
		if err != nil {
			return fmt.Errorf("could not open file %v with err: %v", helperPodFile, err)
		}
	}

	provisioningRetryCount := c.Int(FlagProvisioningRetryCount)
	if provisioningRetryCount < 0 {
		return fmt.Errorf("invalid negative integer flag %v", FlagProvisioningRetryCount)
	}

	deletionRetryCount := c.Int(FlagDeletionRetryCount)
	if deletionRetryCount < 0 {
		return fmt.Errorf("invalid negative integer flag %v", FlagDeletionRetryCount)
	}

	workerThreads := c.Int(FlagWorkerThreads)
	if workerThreads <= 0 {
		return fmt.Errorf("invalid zero or negative integer flag %v", FlagWorkerThreads)
	}

	provisioner, err := NewProvisioner(
		ctx,
		kubeClient,
		configFile,
		namespace,
		helperImage,
		configMapName,
		serviceAccountName,
		helperPodYaml,
		c.Bool(FlagAllowUnsafeHelperPodTemplate),
		provisionerName,
	)
	if err != nil {
		return err
	}
	resyncPeriod := pvController.DefaultResyncPeriod
	informerFactory := informers.NewSharedInformerFactory(kubeClient, resyncPeriod)
	claimInformer := informerFactory.Core().V1().PersistentVolumeClaims().Informer()
	volumeInformer := informerFactory.Core().V1().PersistentVolumes().Informer()
	pc := pvController.NewProvisionController(
		ctx,
		kubeClient,
		provisionerName,
		provisioner,
		pvController.LeaderElection(false),
		pvController.FailedProvisionThreshold(provisioningRetryCount),
		pvController.FailedDeleteThreshold(deletionRetryCount),
		pvController.Threadiness(workerThreads),
		pvController.ClaimsInformer(claimInformer),
		pvController.VolumesInformer(volumeInformer),
	)
	rc := resizeController.NewResizeController(
		DefaultResizerName,
		provisioner,
		kubeClient,
		resyncPeriod,
		informerFactory,
		workqueue.DefaultTypedControllerRateLimiter[string](),
		false,
		resyncPeriod,
	)
	informerFactory.Start(ctx.Done())
	go rc.Run(1, ctx)

	logrus.Debug("Provisioner started")
	pc.Run(ctx)
	logrus.Debug("Provisioner stopped")
	return nil
}

func main() {
	logrus.SetFormatter(&logrus.TextFormatter{FullTimestamp: true})

	a := &cli.Command{
		Version: VERSION,
		Usage:   "Local Path Provisioner",
		Before: func(ctx context.Context, c *cli.Command) (context.Context, error) {
			if c.Bool("debug") {
				logrus.SetLevel(logrus.DebugLevel)
			}
			return ctx, nil
		},
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:    "debug",
				Aliases: []string{"d"},
				Usage:   "enable debug logging level",
				Sources: cli.EnvVars("RANCHER_DEBUG"),
			},
		},
		Commands: []*cli.Command{
			StartCmd(),
		},
		CommandNotFound: cmdNotFound,
		OnUsageError:    onUsageError,
	}

	if err := a.Run(context.Background(), os.Args); err != nil {
		logrus.Fatalf("Critical error: %v", err)
	}
}

func startHealthServer(ctx context.Context, port int, kubeClient clientset.Interface, namespace string) {
	mux := http.NewServeMux()

	mux.HandleFunc("/health", healthHandler)
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		readyHandler(ctx, kubeClient, namespace, w, r)
	})

	address := fmt.Sprintf(":%d", port)
	go func() {
		if err := http.ListenAndServe(address, mux); err != nil {
			logrus.Errorf("Failed to start health server: %v", err)
		}
	}()

	logrus.Infof("Health server started on %s", address)
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte("OK")); err != nil {
		logrus.Warnf("Failed to write health response: %v", err)
	}
}

func readyHandler(ctx context.Context, kubeClient clientset.Interface, namespace string, w http.ResponseWriter, r *http.Request) {
	err := checkReadiness(ctx, kubeClient, namespace)
	if err != nil {
		logrus.Warnf("Readiness check failed: %v", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte("Ready")); err != nil {
		logrus.Warnf("Failed to write readiness response: %v", err)
	}
}

func checkReadiness(ctx context.Context, kubeClient clientset.Interface, namespace string) error {
	tests := []struct {
		name  string
		check func(context.Context) error
	}{
		{"configmaps", func(ctx context.Context) error {
			_, err := kubeClient.CoreV1().ConfigMaps(namespace).List(ctx, metav1.ListOptions{Limit: 1})
			return err
		}},
		{"pods", func(ctx context.Context) error {
			_, err := kubeClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{Limit: 1})
			return err
		}},
		{"persistentvolumeclaims", func(ctx context.Context) error {
			_, err := kubeClient.CoreV1().PersistentVolumeClaims(namespace).List(ctx, metav1.ListOptions{Limit: 1})
			return err
		}},
		{"persistentvolumes", func(ctx context.Context) error {
			_, err := kubeClient.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{Limit: 1})
			return err
		}},
		{"storageclasses", func(ctx context.Context) error {
			_, err := kubeClient.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{Limit: 1})
			return err
		}},
	}

	for _, test := range tests {
		if err := test.check(ctx); err != nil {
			return fmt.Errorf("readiness check %s failed: %w", test.name, err)
		}
	}

	return nil
}
