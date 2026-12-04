/*
 * Copyright (c) 2019-2021, NVIDIA CORPORATION.  All rights reserved.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

func checkMIGManagerBoot(ctx context.Context, nodeName string) error {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	client, err := typedcorev1.NewForConfig(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	node, err := client.Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading MIG configuration for node %s: %w", nodeName, err)
	}
	return checkNodeMIGConfig(node, os.DirFS("/host"))
}

func checkNodeMIGConfig(node *corev1.Node, host fs.FS) error {
	deploy := node.Labels["nvidia.com/gpu.deploy.mig-manager"]
	profile := node.Labels["nvidia.com/mig.config"]
	if profile == "" || deploy == "" || deploy == "false" {
		return nil
	}
	data, err := fs.ReadFile(host, "proc/sys/kernel/random/boot_id")
	if err != nil {
		return fmt.Errorf("reading host boot ID: %w", err)
	}
	bootID := strings.TrimSpace(string(data))
	state := node.Labels["nvidia.com/mig.config.state"]
	if bootID == "" || node.Annotations["nvidia.com/mig-manager.boot-id"] != bootID || state != "success" {
		return fmt.Errorf("waiting for MIG Manager to confirm %q on this boot (state %q)", profile, state)
	}
	return nil
}
