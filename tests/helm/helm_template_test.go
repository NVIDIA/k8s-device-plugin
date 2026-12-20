/**
# Copyright 2024 NVIDIA CORPORATION
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
**/

package helm_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/gruntwork-io/terratest/modules/helm"
	"github.com/gruntwork-io/terratest/modules/logger"

	"github.com/gruntwork-io/terratest/modules/k8s"
)

func TestDevicePluginDaemonsetTemplateRenderedDeployment(t *testing.T) {
	// Path to the helm chart we will test
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	releaseName := "nvidia-device-plugin"
	require.NoError(t, err)

	// Since we aren't deploying any resources, there is no need to setup kubectl authentication or helm home.

	testCases := []struct {
		description string
		options     map[string]string
		// TODO: We should find a better way to define the expected
		expectedContainer v1.Container
	}{
		{
			description: "no options",
			expectedContainer: v1.Container{
				SecurityContext: &v1.SecurityContext{
					AllowPrivilegeEscalation: ptr(false),
					Capabilities: &v1.Capabilities{
						Drop: []v1.Capability{"ALL"},
					},
				},
			},
		},
		{
			description: "set compatWithCPUManager",
			options: map[string]string{
				"compatWithCPUManager": "true",
			},
			expectedContainer: v1.Container{
				SecurityContext: &v1.SecurityContext{
					Privileged: ptr(true),
				},
			},
		},
		{
			description: "set mig-strategy to single",
			options: map[string]string{
				"migStrategy": "single",
			},
			expectedContainer: v1.Container{
				SecurityContext: &v1.SecurityContext{
					Capabilities: &v1.Capabilities{
						Add: []v1.Capability{"SYS_ADMIN"},
					},
				},
			},
		},
		{
			description: "set device-list-strategy to volume-mounts",
			options: map[string]string{
				"deviceListStrategy": "volume-mounts",
			},
			expectedContainer: v1.Container{
				SecurityContext: &v1.SecurityContext{
					Capabilities: &v1.Capabilities{
						Add: []v1.Capability{"SYS_ADMIN"},
					},
				},
			},
		},
	}

	for i, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			// Set up the namespace; confirm that the template renders the expected value for the namespace.
			namespaceName := fmt.Sprintf("k8s-device-plugin-test-%d", i)

			options := &helm.Options{
				SetValues:      tc.options,
				KubectlOptions: k8s.NewKubectlOptions("", "", namespaceName),
				Logger:         logger.Discard,
			}

			// Run RenderTemplate to render the template and capture the output. Note that we use the version without `E`, since
			// we want to assert that the template renders without any errors.
			// Additionally, although we know there is only one yaml file in the template, we deliberately path a templateFiles
			// arg to demonstrate how to select individual templates to render.
			output := helm.RenderTemplate(t, options, helmChartPath, releaseName, []string{"templates/daemonset-device-plugin.yml"})

			// Now we use kubernetes/client-go library to render the template output into the Deployment struct. This will
			// ensure the Deployment resource is rendered correctly.
			var deployment appsv1.Deployment
			helm.UnmarshalK8SYaml(t, output, &deployment)

			require.Equal(t, namespaceName, deployment.Namespace)
			require.Len(t, deployment.Spec.Template.Spec.Containers, 1)

			devicePluginContainer := deployment.Spec.Template.Spec.Containers[0]
			require.EqualValues(t, tc.expectedContainer.SecurityContext, devicePluginContainer.SecurityContext)
		})
	}
}

func TestComponentResourcesTemplateRendered(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	templateFiles := []string{
		"templates/daemonset-device-plugin.yml",
		"templates/daemonset-gfd.yml",
		"templates/daemonset-mps-control-daemon.yml",
	}

	testCases := []struct {
		description string
		options     map[string]string
		// An empty memory limit means the container has no resources set.
		expectedMemoryLimitByContainer map[string]string
	}{
		{
			description: "top-level resources apply to main containers only",
			options: map[string]string{
				"resources.limits.memory": "1Gi",
			},
			expectedMemoryLimitByContainer: map[string]string{
				"nvidia-device-plugin-init":     "",
				"nvidia-device-plugin-sidecar":  "",
				"nvidia-device-plugin-ctr":      "1Gi",
				"gpu-feature-discovery-init":    "",
				"gpu-feature-discovery-sidecar": "",
				"gpu-feature-discovery-ctr":     "1Gi",
				"mps-control-daemon-mounts":     "1Gi",
				"mps-control-daemon-init":       "",
				"mps-control-daemon-sidecar":    "",
				"mps-control-daemon-ctr":        "1Gi",
			},
		},
		{
			description: "values reused from a release without configManager",
			options: map[string]string{
				"configManager":           "null",
				"resources.limits.memory": "1Gi",
			},
			expectedMemoryLimitByContainer: map[string]string{
				"nvidia-device-plugin-init":     "",
				"nvidia-device-plugin-sidecar":  "",
				"nvidia-device-plugin-ctr":      "1Gi",
				"gpu-feature-discovery-init":    "",
				"gpu-feature-discovery-sidecar": "",
				"gpu-feature-discovery-ctr":     "1Gi",
				"mps-control-daemon-mounts":     "1Gi",
				"mps-control-daemon-init":       "",
				"mps-control-daemon-sidecar":    "",
				"mps-control-daemon-ctr":        "1Gi",
			},
		},
		{
			description: "component resources override top-level resources",
			options: map[string]string{
				"resources.limits.memory":               "1Gi",
				"devicePlugin.resources.limits.memory":  "3Gi",
				"gfd.resources.limits.memory":           "2Gi",
				"mps.resources.limits.memory":           "4Gi",
				"configManager.resources.limits.memory": "64Mi",
			},
			expectedMemoryLimitByContainer: map[string]string{
				"nvidia-device-plugin-init":     "64Mi",
				"nvidia-device-plugin-sidecar":  "64Mi",
				"nvidia-device-plugin-ctr":      "3Gi",
				"gpu-feature-discovery-init":    "64Mi",
				"gpu-feature-discovery-sidecar": "64Mi",
				"gpu-feature-discovery-ctr":     "2Gi",
				"mps-control-daemon-mounts":     "4Gi",
				"mps-control-daemon-init":       "64Mi",
				"mps-control-daemon-sidecar":    "64Mi",
				"mps-control-daemon-ctr":        "4Gi",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			setValues := map[string]string{
				"config.name": "external-config",
				"gfd.enabled": "true",
			}
			maps.Copy(setValues, tc.options)
			options := &helm.Options{
				SetValues:      setValues,
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			memoryLimitByContainer := make(map[string]string)
			for _, templateFile := range templateFiles {
				output := helm.RenderTemplate(t, options, helmChartPath, "nvidia-device-plugin", []string{templateFile})

				var daemonset appsv1.DaemonSet
				helm.UnmarshalK8SYaml(t, output, &daemonset)

				podSpec := daemonset.Spec.Template.Spec
				for _, container := range append(podSpec.InitContainers, podSpec.Containers...) {
					memoryLimit := ""
					if limit, ok := container.Resources.Limits[v1.ResourceMemory]; ok {
						memoryLimit = limit.String()
					}
					memoryLimitByContainer[container.Name] = memoryLimit
				}
			}

			require.Equal(t, tc.expectedMemoryLimitByContainer, memoryLimitByContainer)
		})
	}
}

func TestDevicePluginDaemonsetNvidiaDriverCapabilities(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description                   string
		nvidiaDriverCapabilitiesJSON  string
		expectedDriverCapabilitiesEnv *v1.EnvVar
		expectSchemaRejection         bool
	}{
		{
			description:                   "default",
			expectedDriverCapabilitiesEnv: &v1.EnvVar{Name: "NVIDIA_DRIVER_CAPABILITIES", Value: "compute,utility"},
		},
		{
			description:                   "string",
			nvidiaDriverCapabilitiesJSON:  `"all"`,
			expectedDriverCapabilitiesEnv: &v1.EnvVar{Name: "NVIDIA_DRIVER_CAPABILITIES", Value: "all"},
		},
		{
			description:                  "null omits the variable",
			nvidiaDriverCapabilitiesJSON: "null",
		},
		{
			description:                  "empty string omits the variable",
			nvidiaDriverCapabilitiesJSON: `""`,
		},
		{
			description:                  "boolean is rejected",
			nvidiaDriverCapabilitiesJSON: "true",
			expectSchemaRejection:        true,
		},
		{
			description:                  "number is rejected",
			nvidiaDriverCapabilitiesJSON: "1",
			expectSchemaRejection:        true,
		},
		{
			description:                  "list is rejected",
			nvidiaDriverCapabilitiesJSON: `["compute","utility"]`,
			expectSchemaRejection:        true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}
			if tc.nvidiaDriverCapabilitiesJSON != "" {
				options.SetJsonValues = map[string]string{"nvidiaDriverCapabilities": tc.nvidiaDriverCapabilitiesJSON}
			}

			// values.schema.json is enforced even when only the daemonset is selected for output.
			output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-device-plugin.yml"})
			if tc.expectSchemaRejection {
				requireSchemaRejection(t, err, "nvidiaDriverCapabilities")
				return
			}
			require.NoError(t, err)

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)
			require.Len(t, daemonset.Spec.Template.Spec.Containers, 1)

			var driverCapabilitiesEnv *v1.EnvVar
			for _, env := range daemonset.Spec.Template.Spec.Containers[0].Env {
				if env.Name == "NVIDIA_DRIVER_CAPABILITIES" {
					driverCapabilitiesEnv = &env
				}
			}
			require.Equal(t, tc.expectedDriverCapabilitiesEnv, driverCapabilitiesEnv)
		})
	}
}

func TestGFDDaemonsetNodeFeatureOwnerRefs(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description           string
		ownerRefsJSON         string
		expectedOwnerRefsEnv  []v1.EnvVar
		expectSchemaRejection bool
	}{
		{
			description:          "default",
			expectedOwnerRefsEnv: []v1.EnvVar{{Name: "GFD_NODE_FEATURE_OWNER_REFS", Value: "daemonset,pod"}},
		},
		{
			description:          "list of owners",
			ownerRefsJSON:        `"node,ds"`,
			expectedOwnerRefsEnv: []v1.EnvVar{{Name: "GFD_NODE_FEATURE_OWNER_REFS", Value: "node,ds"}},
		},
		{
			description:   "null omits the variable",
			ownerRefsJSON: "null",
		},
		{
			description:   "empty string omits the variable",
			ownerRefsJSON: `""`,
		},
		{
			description:           "trailing comma is rejected",
			ownerRefsJSON:         `"node,"`,
			expectSchemaRejection: true,
		},
		{
			description:           "empty entry is rejected",
			ownerRefsJSON:         `"node,,pod"`,
			expectSchemaRejection: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				SetValues:      map[string]string{"gfd.enabled": "true"},
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}
			if tc.ownerRefsJSON != "" {
				options.SetJsonValues = map[string]string{"gfd.nodeFeatureOwnerRefs": tc.ownerRefsJSON}
			}

			output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-gfd.yml"})
			if tc.expectSchemaRejection {
				requireSchemaRejection(t, err, "gfd.nodeFeatureOwnerRefs")
				return
			}
			require.NoError(t, err)

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)
			require.Len(t, daemonset.Spec.Template.Spec.Containers, 1)

			require.Equal(t, tc.expectedOwnerRefsEnv, envVarsNamed(daemonset.Spec.Template.Spec.Containers[0].Env, "GFD_NODE_FEATURE_OWNER_REFS"))
		})
	}
}

func TestDaemonsetNvidiaVisibleDevices(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	components := []struct {
		valuePath string
		template  string
	}{
		{valuePath: "devicePlugin.nvidiaVisibleDevices", template: "templates/daemonset-device-plugin.yml"},
		{valuePath: "mps.nvidiaVisibleDevices", template: "templates/daemonset-mps-control-daemon.yml"},
	}

	testCases := []struct {
		description               string
		nvidiaVisibleDevicesJSON  string
		expectedVisibleDevicesEnv []v1.EnvVar
		expectSchemaRejection     bool
	}{
		{
			description:               "default",
			expectedVisibleDevicesEnv: []v1.EnvVar{{Name: "NVIDIA_VISIBLE_DEVICES", Value: "all"}},
		},
		{
			description:               "string",
			nvidiaVisibleDevicesJSON:  `"void"`,
			expectedVisibleDevicesEnv: []v1.EnvVar{{Name: "NVIDIA_VISIBLE_DEVICES", Value: "void"}},
		},
		{
			description:               "null falls back to all",
			nvidiaVisibleDevicesJSON:  "null",
			expectedVisibleDevicesEnv: []v1.EnvVar{{Name: "NVIDIA_VISIBLE_DEVICES", Value: "all"}},
		},
		{
			description:               "empty string falls back to all",
			nvidiaVisibleDevicesJSON:  `""`,
			expectedVisibleDevicesEnv: []v1.EnvVar{{Name: "NVIDIA_VISIBLE_DEVICES", Value: "all"}},
		},
		{
			description:              "boolean is rejected",
			nvidiaVisibleDevicesJSON: "true",
			expectSchemaRejection:    true,
		},
		{
			description:              "number is rejected",
			nvidiaVisibleDevicesJSON: "1",
			expectSchemaRejection:    true,
		},
		{
			description:              "list is rejected",
			nvidiaVisibleDevicesJSON: `["0","1"]`,
			expectSchemaRejection:    true,
		},
	}

	for _, component := range components {
		for _, tc := range testCases {
			t.Run(component.valuePath+"/"+tc.description, func(t *testing.T) {
				options := &helm.Options{
					KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
					Logger:         logger.Discard,
				}
				if tc.nvidiaVisibleDevicesJSON != "" {
					options.SetJsonValues = map[string]string{component.valuePath: tc.nvidiaVisibleDevicesJSON}
				}

				output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{component.template})
				if tc.expectSchemaRejection {
					requireSchemaRejection(t, err, component.valuePath)
					return
				}
				require.NoError(t, err)

				var daemonset appsv1.DaemonSet
				helm.UnmarshalK8SYaml(t, output, &daemonset)
				require.Len(t, daemonset.Spec.Template.Spec.Containers, 1)

				require.Equal(t, tc.expectedVisibleDevicesEnv, envVarsNamed(daemonset.Spec.Template.Spec.Containers[0].Env, "NVIDIA_VISIBLE_DEVICES"))
			})
		}
	}
}

func TestDevicePluginDaemonsetNvidiaDevRoot(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description           string
		options               map[string]string
		expectedDevRootEnv    *v1.EnvVar
		expectSchemaRejection bool
	}{
		{
			description: "default",
		},
		{
			description:        "string",
			options:            map[string]string{"nvidiaDevRoot": "/dev-root"},
			expectedDevRootEnv: &v1.EnvVar{Name: "NVIDIA_DEV_ROOT", Value: "/dev-root"},
		},
		{
			description:           "number is rejected",
			options:               map[string]string{"nvidiaDevRoot": "1"},
			expectSchemaRejection: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				SetValues:      tc.options,
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-device-plugin.yml"})
			if tc.expectSchemaRejection {
				requireSchemaRejection(t, err, "nvidiaDevRoot")
				return
			}
			require.NoError(t, err)

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)
			require.Len(t, daemonset.Spec.Template.Spec.Containers, 1)

			var devRootEnv *v1.EnvVar
			for _, env := range daemonset.Spec.Template.Spec.Containers[0].Env {
				if env.Name == "NVIDIA_DEV_ROOT" {
					devRootEnv = &env
				}
			}
			require.Equal(t, tc.expectedDevRootEnv, devRootEnv)
		})
	}
}

func TestDevicePluginDaemonsetImageTag(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	chartYAML, err := os.ReadFile(filepath.Join(helmChartPath, "Chart.yaml"))
	require.NoError(t, err)
	var chartMetadata struct {
		AppVersion string `json:"appVersion"`
	}
	require.NoError(t, yaml.Unmarshal(chartYAML, &chartMetadata))
	defaultImage := "nvcr.io/nvidia/k8s-device-plugin:v" + chartMetadata.AppVersion

	testCases := []struct {
		description   string
		options       map[string]string
		jsonOptions   map[string]string
		expectedImage string
	}{
		{
			description:   "default",
			expectedImage: defaultImage,
		},
		{
			description:   "empty tag",
			options:       map[string]string{"image.tag": ""},
			expectedImage: defaultImage,
		},
		{
			description:   "string tag",
			options:       map[string]string{"image.tag": "v0.17.0"},
			expectedImage: "nvcr.io/nvidia/k8s-device-plugin:v0.17.0",
		},
		{
			// --set parses an all-digit tag as a number.
			description:   "numeric tag",
			options:       map[string]string{"image.tag": "123"},
			expectedImage: "nvcr.io/nvidia/k8s-device-plugin:123",
		},
		{
			description:   "zero tag",
			options:       map[string]string{"image.tag": "0"},
			expectedImage: "nvcr.io/nvidia/k8s-device-plugin:0",
		},
		{
			// --set-json and values files load numbers as float64.
			description:   "large numeric tag from JSON",
			jsonOptions:   map[string]string{"image.tag": "20260101"},
			expectedImage: "nvcr.io/nvidia/k8s-device-plugin:20260101",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				SetValues:      tc.options,
				SetJsonValues:  tc.jsonOptions,
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			output := helm.RenderTemplate(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-device-plugin.yml"})

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)
			require.Len(t, daemonset.Spec.Template.Spec.Containers, 1)
			require.Equal(t, tc.expectedImage, daemonset.Spec.Template.Spec.Containers[0].Image)
		})
	}
}

func TestComponentHostNetworkTemplateRendered(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	templateFileByComponent := map[string]string{
		"devicePlugin": "templates/daemonset-device-plugin.yml",
		"gfd":          "templates/daemonset-gfd.yml",
		"mps":          "templates/daemonset-mps-control-daemon.yml",
	}

	testCases := []struct {
		description           string
		setValue              string
		setStringValue        string
		expectedHostNetwork   bool
		expectSchemaRejection bool
	}{
		{
			description: "default",
		},
		{
			description:         "true",
			setValue:            "true",
			expectedHostNetwork: true,
		},
		{
			description:           "string is rejected",
			setStringValue:        "false",
			expectSchemaRejection: true,
		},
	}

	for component, templateFile := range templateFileByComponent {
		for _, tc := range testCases {
			t.Run(component+"/"+tc.description, func(t *testing.T) {
				hostNetworkKey := component + ".enableHostNetwork"
				options := &helm.Options{
					SetValues: map[string]string{
						"config.name": "external-config",
						"gfd.enabled": "true",
					},
					SetStrValues:   map[string]string{},
					KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
					Logger:         logger.Discard,
				}
				if tc.setValue != "" {
					options.SetValues[hostNetworkKey] = tc.setValue
				}
				if tc.setStringValue != "" {
					options.SetStrValues[hostNetworkKey] = tc.setStringValue
				}

				output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{templateFile})
				if tc.expectSchemaRejection {
					requireSchemaRejection(t, err, hostNetworkKey)
					return
				}
				require.NoError(t, err)

				var daemonset appsv1.DaemonSet
				helm.UnmarshalK8SYaml(t, output, &daemonset)
				require.Equal(t, tc.expectedHostNetwork, daemonset.Spec.Template.Spec.HostNetwork)
			})
		}
	}
}

func TestStringMapValuesTemplateRendered(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description       string
		options           map[string]string
		stringOptions     map[string]string
		jsonOptions       map[string]string
		rejectedValuePath string
		verifyDaemonSet   func(t *testing.T, daemonset appsv1.DaemonSet)
	}{
		{
			description: "config.map entry as a YAML string",
			jsonOptions: map[string]string{"config.map": `{"default": "version: v1"}`},
			verifyDaemonSet: func(t *testing.T, daemonset appsv1.DaemonSet) {
				require.Contains(t, daemonset.Spec.Template.Annotations, "checksum/config")
			},
		},
		{
			description:       "config.map entry that is not a YAML string is rejected",
			jsonOptions:       map[string]string{"config.map": `{"default": {"version": "v1"}}`},
			rejectedValuePath: "config.map.default",
		},
		{
			description:   "quoted pod annotation",
			stringOptions: map[string]string{"podAnnotations.example": "1"},
			verifyDaemonSet: func(t *testing.T, daemonset appsv1.DaemonSet) {
				require.Equal(t, map[string]string{"example": "1"}, daemonset.Spec.Template.Annotations)
			},
		},
		{
			description:       "numeric pod annotation is rejected",
			options:           map[string]string{"podAnnotations.example": "1"},
			rejectedValuePath: "podAnnotations.example",
		},
		{
			description:   "quoted node selector",
			stringOptions: map[string]string{"nodeSelector.example": "true"},
			verifyDaemonSet: func(t *testing.T, daemonset appsv1.DaemonSet) {
				require.Equal(t, map[string]string{"example": "true"}, daemonset.Spec.Template.Spec.NodeSelector)
			},
		},
		{
			description:       "boolean node selector is rejected",
			options:           map[string]string{"nodeSelector.example": "true"},
			rejectedValuePath: "nodeSelector.example",
		},
		{
			description:   "quoted selector label override",
			stringOptions: map[string]string{"selectorLabelsOverride.example": "1"},
			verifyDaemonSet: func(t *testing.T, daemonset appsv1.DaemonSet) {
				require.Equal(t, map[string]string{"example": "1"}, daemonset.Spec.Selector.MatchLabels)
			},
		},
		{
			description:       "numeric selector label override is rejected",
			options:           map[string]string{"selectorLabelsOverride.example": "1"},
			rejectedValuePath: "selectorLabelsOverride.example",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				SetValues:      tc.options,
				SetStrValues:   tc.stringOptions,
				SetJsonValues:  tc.jsonOptions,
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-device-plugin.yml"})
			if tc.rejectedValuePath != "" {
				requireSchemaRejection(t, err, tc.rejectedValuePath)
				return
			}
			require.NoError(t, err)

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)
			tc.verifyDaemonSet(t, daemonset)
		})
	}
}

func TestImagePullSecretsTemplateRendered(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description              string
		options                  map[string]string
		jsonOptions              map[string]string
		rejectedValuePath        string
		expectedImagePullSecrets []v1.LocalObjectReference
	}{
		{
			description:              "secret name",
			options:                  map[string]string{"imagePullSecrets[0].name": "registry-secret"},
			expectedImagePullSecrets: []v1.LocalObjectReference{{Name: "registry-secret"}},
		},
		{
			// Kubernetes accepts entries without a name and the kubelet skips them.
			description:              "empty entry",
			jsonOptions:              map[string]string{"imagePullSecrets": "[{}]"},
			expectedImagePullSecrets: []v1.LocalObjectReference{{}},
		},
		{
			description:       "bare string is rejected",
			options:           map[string]string{"imagePullSecrets[0]": "registry-secret"},
			rejectedValuePath: "imagePullSecrets.0",
		},
		{
			description:       "numeric name is rejected",
			options:           map[string]string{"imagePullSecrets[0].name": "123"},
			rejectedValuePath: "imagePullSecrets.0.name",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				SetValues:      tc.options,
				SetJsonValues:  tc.jsonOptions,
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-device-plugin.yml"})
			if tc.rejectedValuePath != "" {
				requireSchemaRejection(t, err, tc.rejectedValuePath)
				return
			}
			require.NoError(t, err)

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)
			require.Equal(t, tc.expectedImagePullSecrets, daemonset.Spec.Template.Spec.ImagePullSecrets)
		})
	}
}

func TestDevicePluginDaemonsetAffinityTemplateRendered(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description           string
		options               map[string]string
		expectedAffinity      bool
		expectSchemaRejection bool
	}{
		{
			description:      "default",
			expectedAffinity: true,
		},
		{
			description:      "null clears the default",
			options:          map[string]string{"affinity": "null"},
			expectedAffinity: false,
		},
		{
			// Releases installed with --set affinity= store an empty string.
			description:      "empty string clears the default",
			options:          map[string]string{"affinity": ""},
			expectedAffinity: false,
		},
		{
			description:           "other string is rejected",
			options:               map[string]string{"affinity": "gpu-nodes"},
			expectSchemaRejection: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				SetValues:      tc.options,
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			output, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-device-plugin.yml"})
			if tc.expectSchemaRejection {
				requireSchemaRejection(t, err, "affinity")
				return
			}
			require.NoError(t, err)

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)
			require.Equal(t, tc.expectedAffinity, daemonset.Spec.Template.Spec.Affinity != nil)
		})
	}
}

func TestDisableMPSWithMPSSharingConfig(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description string
		options     map[string]string
		template    string
		expectError bool
	}{
		{
			description: "device plugin enabled is rejected",
			template:    "templates/daemonset-device-plugin.yml",
			expectError: true,
		},
		{
			// GFD reads the sharing config only for labels and needs no MPS control daemon.
			description: "standalone GFD is allowed",
			options:     map[string]string{"devicePlugin.enabled": "false", "gfd.enabled": "true"},
			template:    "templates/daemonset-gfd.yml",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			values := map[string]string{"mps.disableMPS": "true"}
			maps.Copy(values, tc.options)
			options := &helm.Options{
				SetValues:      values,
				SetStrValues:   map[string]string{"config.map.default": mpsSharingConfig},
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			_, err := helm.RenderTemplateE(t, options, helmChartPath, "nvidia-device-plugin", []string{tc.template})
			if tc.expectError {
				require.ErrorContains(t, err, "'mps.disableMPS' is set to true, but at least one entry in 'config.map' enables MPS sharing.")
				return
			}
			require.NoError(t, err)
		})
	}
}

// Helm 3.18 switched JSON schema validators, so the error names a value as
// "/devicePlugin/enableHostNetwork" from then on and as "devicePlugin.enableHostNetwork" before it.
// envVarsNamed returns every match because duplicate entries break strategic merge patches on helm upgrade.
func TestDevicePluginDaemonsetEmbeddedConfigCapabilities(t *testing.T) {
	helmChartPath, err := filepath.Abs("../../deployments/helm/nvidia-device-plugin")
	require.NoError(t, err)

	testCases := []struct {
		description          string
		options              map[string]string
		jsonOptions          map[string]string
		expectSysAdmin       bool
		expectMigMonitorEnvs bool
	}{
		{
			description: "embedded time-slicing config",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nflags:\n  migStrategy: none\nsharing:\n  timeSlicing:\n    resources:\n    - name: nvidia.com/gpu\n      replicas: 4\n"}`,
			},
		},
		{
			description: "embedded configs without flags",
			jsonOptions: map[string]string{
				"config.map":     `{"a": "version: v1\n", "b": "version: v1\n"}`,
				"config.default": `"a"`,
			},
		},
		{
			description: "embedded config with empty flags",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nflags:\n  plugin:\n"}`,
			},
		},
		{
			description: "one embedded config uses a MIG strategy",
			jsonOptions: map[string]string{
				"config.map":     `{"default": "version: v1\nflags:\n  migStrategy: none\n", "mig-mixed": "version: v1\nflags:\n  migStrategy: mixed\n"}`,
				"config.default": `"default"`,
			},
			expectSysAdmin:       true,
			expectMigMonitorEnvs: true,
		},
		{
			description: "one embedded config lists volume-mounts",
			jsonOptions: map[string]string{
				"config.map":     `{"a": "version: v1\nflags:\n  plugin:\n    deviceListStrategy: [envvar, volume-mounts]\n", "b": "version: v1\nflags:\n  plugin:\n    deviceListStrategy: envvar\n"}`,
				"config.default": `"a"`,
			},
			expectSysAdmin: true,
		},
		{
			description: "embedded config uses mixed-case MIG strategy keys",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nFlags:\n  MigStrategy: mixed\n"}`,
			},
			expectSysAdmin:       true,
			expectMigMonitorEnvs: true,
		},
		{
			description: "embedded config uses mixed-case volume-mounts keys",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nflags:\n  Plugin:\n    DeviceListStrategy: volume-mounts\n"}`,
			},
			expectSysAdmin: true,
		},
		// When keys differ only in case, the plugin's decoder applies them in
		// sorted key order and the last one wins. The chart follows the same rule.
		{
			description: "lowercase device list strategy key overrides volume-mounts",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nflags:\n  plugin:\n    DeviceListStrategy: volume-mounts\n    deviceListStrategy: envvar\n"}`,
			},
		},
		{
			description: "lowercase device list strategy key sets volume-mounts",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nflags:\n  plugin:\n    deviceListStrategy: volume-mounts\n    DeviceListStrategy: envvar\n"}`,
			},
			expectSysAdmin: true,
		},
		{
			description: "null plugin in a later flags key drops volume-mounts",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nFlags:\n  plugin:\n    deviceListStrategy: volume-mounts\nflags:\n  plugin:\n"}`,
			},
		},
		{
			description: "lowercase MIG strategy key overrides mixed",
			jsonOptions: map[string]string{
				"config.map": `{"default": "version: v1\nflags:\n  MigStrategy: mixed\n  migStrategy: none\n"}`,
			},
		},
		{
			description:          "external config",
			options:              map[string]string{"config.name": "external-configs"},
			expectSysAdmin:       true,
			expectMigMonitorEnvs: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			options := &helm.Options{
				SetValues:      tc.options,
				SetJsonValues:  tc.jsonOptions,
				KubectlOptions: k8s.NewKubectlOptions("", "", "k8s-device-plugin-test"),
				Logger:         logger.Discard,
			}

			output := helm.RenderTemplate(t, options, helmChartPath, "nvidia-device-plugin", []string{"templates/daemonset-device-plugin.yml"})

			var daemonset appsv1.DaemonSet
			helm.UnmarshalK8SYaml(t, output, &daemonset)

			var pluginContainer *v1.Container
			for i, c := range daemonset.Spec.Template.Spec.Containers {
				if c.Name == "nvidia-device-plugin-ctr" {
					pluginContainer = &daemonset.Spec.Template.Spec.Containers[i]
				}
			}
			require.NotNil(t, pluginContainer)

			sc := pluginContainer.SecurityContext
			require.NotNil(t, sc)
			hasSysAdmin := sc.Capabilities != nil && slices.Contains(sc.Capabilities.Add, "SYS_ADMIN")
			require.Equal(t, tc.expectSysAdmin, hasSysAdmin)

			hasMigMonitorEnv := slices.ContainsFunc(pluginContainer.Env, func(e v1.EnvVar) bool {
				return e.Name == "NVIDIA_MIG_MONITOR_DEVICES"
			})
			require.Equal(t, tc.expectMigMonitorEnvs, hasMigMonitorEnv)
		})
	}
}

func envVarsNamed(envs []v1.EnvVar, name string) []v1.EnvVar {
	var matches []v1.EnvVar
	for _, env := range envs {
		if env.Name == name {
			matches = append(matches, env)
		}
	}
	return matches
}

func requireSchemaRejection(t *testing.T, err error, valuePath string) {
	t.Helper()
	require.ErrorContains(t, err, "values don't meet the specifications of the schema")
	jsonPointer := "/" + strings.ReplaceAll(valuePath, ".", "/")
	require.Truef(t, strings.Contains(err.Error(), jsonPointer) || strings.Contains(err.Error(), valuePath+":"),
		"schema error does not name %q: %v", valuePath, err)
}

func ptr[T any](x T) *T {
	return &x
}
