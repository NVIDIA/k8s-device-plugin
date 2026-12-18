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
			description: "missing pod is skipped without the node source",
			podName:     "test-pod",
			objects:     []runtime.Object{node},
			sources:     []string{"daemonset", "pod"},
			expected:    []metav1.OwnerReference{},
		},
		{
			description: "missing pod returns an error with the node source",
			podName:     "test-pod",
			objects:     []runtime.Object{node},
			sources:     []string{"node", "pod"},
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
			description: "invalid source is skipped without the node source",
			sources:     []string{"test-invalid"},
			expected:    []metav1.OwnerReference{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			client := fake.NewClientset(tc.objects...)
			nodeConfig := flags.NodeConfig{Name: "test-node", Namespace: "test-namespace", PodName: tc.podName, OwnerRefs: *cli.NewStringSlice(tc.sources...)}

			ownerRefs, err := ResolveOwnerReferences(context.Background(), client, nodeConfig)
			if tc.expectError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expected, ownerRefs)
		})
	}
}

func TestValidateOwnerRefSources(t *testing.T) {
	require.NoError(t, ValidateOwnerRefSources([]string{"node", "daemonset", "ds", "pod"}))
	require.NoError(t, ValidateOwnerRefSources(nil))
	require.Error(t, ValidateOwnerRefSources([]string{"daemonset", "test-invalid"}))
}
