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
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"

	"github.com/NVIDIA/k8s-device-plugin/internal/flags"
)

const (
	ownerRefNode      = "node"
	ownerRefDaemonSet = "daemonset"
	ownerRefDS        = "ds"
	ownerRefPod       = "pod"
)

// ValidateOwnerRefSources returns an error if any of the sources is not a
// supported NodeFeature owner.
func ValidateOwnerRefSources(sources []string) error {
	for _, source := range sources {
		switch source {
		case ownerRefNode, ownerRefDaemonSet, ownerRefDS, ownerRefPod:
		default:
			return invalidOwnerRefSourceError(source)
		}
	}
	return nil
}

func invalidOwnerRefSourceError(source string) error {
	return fmt.Errorf("invalid node-feature-owner-refs value %q: must be %q, %q (or %q) or %q", source, ownerRefNode, ownerRefDaemonSet, ownerRefDS, ownerRefPod)
}

// ResolveOwnerReferences returns the owner references for the NodeFeature
// object, in the order of the sources configured in nodeConfig. A resolution
// failure is only returned as an error if the node is one of the sources.
func ResolveOwnerReferences(ctx context.Context, client kubernetes.Interface, nodeConfig flags.NodeConfig) ([]metav1.OwnerReference, error) {
	sources := nodeConfig.OwnerRefs.Value()
	ownerRefs := make([]metav1.OwnerReference, 0, len(sources))
	for _, source := range sources {
		ownerRef, err := resolveOwnerReference(ctx, client, nodeConfig, source)
		if err != nil {
			// Without the node owner the NodeFeature would be orphaned when the node is deleted.
			if slices.Contains(sources, ownerRefNode) {
				return nil, err
			}
			// Log the error but continue without owner references.
			klog.Warningf("Failed to resolve owner references: %v", err)
		}
		if ownerRef != nil {
			ownerRefs = append(ownerRefs, *ownerRef)
		}
	}
	return ownerRefs, nil
}

func resolveOwnerReference(ctx context.Context, client kubernetes.Interface, nodeConfig flags.NodeConfig, source string) (*metav1.OwnerReference, error) {
	switch source {
	case ownerRefNode:
		return resolveNodeOwnerReference(ctx, client, nodeConfig.Name)
	case ownerRefDaemonSet, ownerRefDS:
		return resolveDaemonSetOwnerReference(ctx, client, nodeConfig.Namespace, nodeConfig.PodName)
	case ownerRefPod:
		return resolvePodOwnerReference(ctx, client, nodeConfig.Namespace, nodeConfig.PodName)
	default:
		return nil, invalidOwnerRefSourceError(source)
	}
}

func resolveNodeOwnerReference(ctx context.Context, client kubernetes.Interface, nodeName string) (*metav1.OwnerReference, error) {
	node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("cannot resolve Node owner reference %q: %w", nodeName, err)
	}
	return &metav1.OwnerReference{APIVersion: "v1", Kind: "Node", Name: node.Name, UID: node.UID}, nil
}

// resolveDaemonSetOwnerReference returns the DaemonSet that owns this pod, or
// nil if the pod name is not set or the pod is not owned by a DaemonSet.
func resolveDaemonSetOwnerReference(ctx context.Context, client kubernetes.Interface, namespace, podName string) (*metav1.OwnerReference, error) {
	pod, err := getSelfPod(ctx, client, namespace, podName)
	if pod == nil || err != nil {
		return nil, err
	}
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "DaemonSet" {
			return &metav1.OwnerReference{
				APIVersion: ref.APIVersion,
				Kind:       ref.Kind,
				Name:       ref.Name,
				UID:        ref.UID,
				Controller: new(true),
			}, nil
		}
	}
	klog.Info("Pod is not owned by a DaemonSet, skipping DaemonSet owner reference")
	return nil, nil
}

// resolvePodOwnerReference returns this pod, or nil if the pod name is not set.
func resolvePodOwnerReference(ctx context.Context, client kubernetes.Interface, namespace, podName string) (*metav1.OwnerReference, error) {
	pod, err := getSelfPod(ctx, client, namespace, podName)
	if pod == nil || err != nil {
		return nil, err
	}
	return &metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: pod.Name, UID: pod.UID}, nil
}

func getSelfPod(ctx context.Context, client kubernetes.Interface, namespace, podName string) (*corev1.Pod, error) {
	if podName == "" {
		klog.Info("Pod name not provided, skipping owner reference resolution")
		return nil, nil
	}
	pod, err := client.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to get pod %s/%s: %w", namespace, podName, err)
	}
	return pod, nil
}
