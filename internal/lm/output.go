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

package lm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	nfdclientset "sigs.k8s.io/node-feature-discovery/api/generated/clientset/versioned"
	nfdv1alpha1 "sigs.k8s.io/node-feature-discovery/api/nfd/v1alpha1"

	"github.com/google/renameio"

	spec "github.com/NVIDIA/k8s-device-plugin/api/config/v1"
	"github.com/NVIDIA/k8s-device-plugin/internal/flags"
)

// Outputer defines a mechanism to output labels.
type Outputer interface {
	Output(Labels) error
}

// TODO: Replace this with functional options.
func NewOutputer(config *spec.Config, clientSets flags.ClientSets, nodeName, namespace string, ownerRefs []metav1.OwnerReference) (Outputer, error) {
	if config.Flags.UseNodeFeatureAPI == nil || !*config.Flags.UseNodeFeatureAPI {
		return ToFile(*config.Flags.GFD.OutputFile), nil
	}

	o := nodeFeatureObject{
		nodeName:     nodeName,
		namespace:    namespace,
		nfdClientset: clientSets.NFD,
		ownerRefs:    ownerRefs,
	}
	return &o, nil
}

func ToFile(path string) Outputer {
	if path == "" {
		return &toWriter{os.Stdout}
	}

	o := toFile(path)
	return &o
}

// toFile writes to the specified file.
type toFile string

// toWriter writes to the specified writer
type toWriter struct {
	io.Writer
}

func (path *toFile) Output(labels Labels) error {
	klog.Infof("Writing labels to output file %v", *path)

	buffer := new(bytes.Buffer)
	output := &toWriter{buffer}
	if err := output.Output(labels); err != nil {
		return fmt.Errorf("error writing labels to buffer: %v", err)
	}
	// write file atomically
	if err := renameio.WriteFile(string(*path), buffer.Bytes(), 0644); err != nil {
		return fmt.Errorf("error atomically writing file '%s': %w", *path, err)
	}
	return nil
}

func (output *toWriter) Output(labels Labels) error {
	for k, v := range labels {
		_, err := fmt.Fprintf(output, "%s=%s\n", k, v)
		if err != nil {
			return err
		}
	}
	return nil
}

const nodeFeatureVendorPrefix = "nvidia-features-for"

type nodeFeatureObject struct {
	nodeName     string
	namespace    string
	nfdClientset nfdclientset.Interface
	ownerRefs    []metav1.OwnerReference
}

// Output creates/updates the node-specific NodeFeature custom resource.
func (n *nodeFeatureObject) Output(labels Labels) error {
	nodename := n.nodeName
	if nodename == "" {
		return fmt.Errorf("required flag %q not set", "node-name")
	}
	namespace := n.namespace
	nodeFeatureName := strings.Join([]string{nodeFeatureVendorPrefix, nodename}, "-")

	nfr, err := n.nfdClientset.NfdV1alpha1().NodeFeatures(namespace).Get(context.TODO(), nodeFeatureName, metav1.GetOptions{})
	if err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("failed to get NodeFeature object: %w", err)
	}

	if errors.IsNotFound(err) {
		klog.Infof("creating NodeFeature object %s", nodeFeatureName)
		nfr = &nfdv1alpha1.NodeFeature{
			Name:            nodeFeatureName,
			Labels:          map[string]string{nfdv1alpha1.NodeFeatureObjNodeNameLabel: nodename},
			OwnerReferences: n.ownerRefs,
			Spec:            nfdv1alpha1.NodeFeatureSpec{Features: *nfdv1alpha1.NewFeatures(), Labels: labels},
		}
		nfrCreated, err := n.nfdClientset.NfdV1alpha1().NodeFeatures(namespace).Create(context.TODO(), nfr, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("failed to create NodeFeature object %q: %w", nfr.Name, err)
		}
		klog.Infof("created NodeFeature object %v", nfrCreated)
		return nil
	}

	nfrUpdated := nfr.DeepCopy()
	nfrUpdated.Labels = map[string]string{nfdv1alpha1.NodeFeatureObjNodeNameLabel: nodename}
	nfrUpdated.Spec = nfdv1alpha1.NodeFeatureSpec{Features: *nfdv1alpha1.NewFeatures(), Labels: labels}
	nfrUpdated.OwnerReferences = n.ownerRefs

	if apiequality.Semantic.DeepEqual(nfr, nfrUpdated) {
		klog.Infof("no changes in NodeFeature object %s", nodeFeatureName)
		return nil
	}

	klog.Infof("Updating NodeFeature object %s", nodeFeatureName)
	nfrUpdated, err = n.nfdClientset.NfdV1alpha1().NodeFeatures(namespace).Update(context.TODO(), nfrUpdated, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("failed to update NodeFeature object %q: %w", nfr.Name, err)
	}
	klog.Infof("NodeFeature object updated: %v", nfrUpdated)
	return nil
}
