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
	"flag"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCheckNodeMIGConfig(t *testing.T) {
	host := fstest.MapFS{"proc/sys/kernel/random/boot_id": {Data: []byte("current-boot\n")}}
	for _, tc := range []struct {
		name, deploy, profile, state, annotation string
		ready                                    bool
	}{
		{"previous boot", "true", "all-1g.16gb", "success", "previous-boot", false},
		{"no boot annotation", "true", "all-1g.16gb", "success", "", false},
		{"layout restored", "true", "all-1g.16gb", "success", "current-boot", true},
		{"pending", "true", "custom", "pending", "current-boot", false},
		{"failed", "true", "custom", "failed", "current-boot", false},
		{"rebooting", "true", "custom", "rebooting", "current-boot", false},
		{"manager disabled", "false", "custom", "", "", true},
		{"no manager", "", "custom", "", "", true},
		{"no selected config", "true", "", "", "", true},
		{"disabled layout confirmed", "true", "all-disabled", "success", "current-boot", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
				Labels:      map[string]string{"nvidia.com/gpu.deploy.mig-manager": tc.deploy, "nvidia.com/mig.config": tc.profile, "nvidia.com/mig.config.state": tc.state},
				Annotations: map[string]string{"nvidia.com/mig-manager.boot-id": tc.annotation},
			}}
			err := checkNodeMIGConfig(node, host)
			if tc.ready {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "waiting for MIG Manager")
			}
		})
	}
}

func TestDeferRegistrationWhenMIGManagerStateIsUnavailable(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	c := cli.NewContext(cli.NewApp(), flag.NewFlagSet("plugin", flag.ContinueOnError), nil)
	c.Context = t.Context()
	plugins, retry, err := startPlugins(c, &options{migManagerNodeName: "worker"})
	require.NoError(t, err)
	require.True(t, retry)
	require.Empty(t, plugins)
}
