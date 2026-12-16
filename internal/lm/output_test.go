/**
# Copyright 2026 NVIDIA CORPORATION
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

package lm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	spec "github.com/NVIDIA/k8s-device-plugin/api/config/v1"
	"github.com/NVIDIA/k8s-device-plugin/internal/flags"
)

func TestResolveOwnerReferences(t *testing.T) {
	dsPod := &corev1.Pod{
		Name:      "test-pod",
		Namespace: "test-namespace",
		UID:       "pod-uid",
		OwnerReferences: []metav1.OwnerReference{
			{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "test-daemonset", UID: "ds-uid"},
		},
	}
	standalonePod := &corev1.Pod{Name: "test-pod", Namespace: "test-namespace", UID: "pod-uid"}
	node := &corev1.Node{Name: "test-node", UID: "node-uid"}

	dsRef := metav1.OwnerReference{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "test-daemonset", UID: "ds-uid", Controller: new(true)}
	podRef := metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: "test-pod", UID: "pod-uid"}
	nodeRef := metav1.OwnerReference{APIVersion: "v1", Kind: "Node", Name: "test-node", UID: "node-uid"}

	testCases := []struct {
		description string
		podName     string
		objects     []runtime.Object
		sources     []string
		expected    []metav1.OwnerReference
		expectError bool
	}{
		{
			description: "default sources return DaemonSet and Pod",
			podName:     "test-pod",
			objects:     []runtime.Object{dsPod, node},
			sources:     []string{"daemonset", "pod"},
			expected:    []metav1.OwnerReference{dsRef, podRef},
		},
		{
			description: "ds is an alias of daemonset",
			podName:     "test-pod",
			objects:     []runtime.Object{dsPod},
			sources:     []string{"ds"},
			expected:    []metav1.OwnerReference{dsRef},
		},
		{
			description: "node source returns only the node",
			podName:     "test-pod",
			objects:     []runtime.Object{dsPod, node},
			sources:     []string{"node"},
			expected:    []metav1.OwnerReference{nodeRef},
		},
		{
			description: "sources keep their order",
			podName:     "test-pod",
			objects:     []runtime.Object{dsPod, node},
			sources:     []string{"pod", "node", "daemonset"},
			expected:    []metav1.OwnerReference{podRef, nodeRef, dsRef},
		},
		{
			description: "empty sources return no owners",
			podName:     "test-pod",
			objects:     []runtime.Object{dsPod, node},
			sources:     []string{},
			expected:    []metav1.OwnerReference{},
		},
		{
			description: "missing pod name skips pod and DaemonSet",
			objects:     []runtime.Object{node},
			sources:     []string{"daemonset", "pod"},
			expected:    []metav1.OwnerReference{},
		},
		{
			description: "missing pod returns an error",
			podName:     "test-pod",
			objects:     []runtime.Object{node},
			sources:     []string{"daemonset", "pod"},
			expectError: true,
		},
		{
			description: "pod not owned by a DaemonSet returns only the pod",
			podName:     "test-pod",
			objects:     []runtime.Object{standalonePod},
			sources:     []string{"daemonset", "pod"},
			expected:    []metav1.OwnerReference{podRef},
		},
		{
			description: "missing node returns an error",
			podName:     "test-pod",
			objects:     []runtime.Object{dsPod},
			sources:     []string{"node"},
			expectError: true,
		},
		{
			description: "invalid source returns an error",
			sources:     []string{"test-invalid"},
			expectError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			client := fake.NewClientset(tc.objects...)
			nodeConfig := flags.NodeConfig{Name: "test-node", Namespace: "test-namespace", PodName: tc.podName}

			ownerRefs, err := resolveOwnerReferences(context.Background(), client, nodeConfig, tc.sources)
			if tc.expectError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expected, ownerRefs)
		})
	}
}

func TestNewOutputerFailsWhenNodeOwnerCannotBeResolved(t *testing.T) {
	config := &spec.Config{Flags: spec.Flags{CommandLineFlags: spec.CommandLineFlags{UseNodeFeatureAPI: new(true)}}}
	nodeConfig := flags.NodeConfig{Name: "test-node", Namespace: "test-namespace", OwnerRefs: *cli.NewStringSlice("node")}

	_, err := NewOutputer(config, nodeConfig, flags.ClientSets{Core: fake.NewClientset()})
	require.Error(t, err)
}

func TestNewOutputerContinuesWhenPodOwnerCannotBeResolved(t *testing.T) {
	config := &spec.Config{Flags: spec.Flags{CommandLineFlags: spec.CommandLineFlags{UseNodeFeatureAPI: new(true)}}}
	nodeConfig := flags.NodeConfig{Name: "test-node", Namespace: "test-namespace", PodName: "test-pod", OwnerRefs: *cli.NewStringSlice("daemonset", "pod")}

	_, err := NewOutputer(config, nodeConfig, flags.ClientSets{Core: fake.NewClientset()})
	require.NoError(t, err)
}

func TestNewOutputerFailsOnInvalidOwnerRefs(t *testing.T) {
	config := &spec.Config{Flags: spec.Flags{CommandLineFlags: spec.CommandLineFlags{UseNodeFeatureAPI: new(true)}}}
	nodeConfig := flags.NodeConfig{Name: "test-node", Namespace: "test-namespace", OwnerRefs: *cli.NewStringSlice("daemonset", "test-invalid")}

	_, err := NewOutputer(config, nodeConfig, flags.ClientSets{Core: fake.NewClientset()})
	require.Error(t, err)
}
