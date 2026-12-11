/*
 * Copyright (c) 2026, NVIDIA CORPORATION.  All rights reserved.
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

package rm

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	pluginapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

func TestDeviceDeepCopy(t *testing.T) {
	original := &Device{
		Device: pluginapi.Device{
			ID:     "GPU-A::1",
			Health: pluginapi.Healthy,
			Topology: &pluginapi.TopologyInfo{
				Nodes: []*pluginapi.NUMANode{{ID: 1}},
			},
		},
		Paths:             []string{"/dev/nvidia0"},
		Index:             "0",
		TotalMemory:       1024,
		ComputeCapability: "9.0",
		Replicas:          2,
	}

	c := original.DeepCopy()
	require.NotSame(t, original, c)
	require.True(t, proto.Equal(&original.Device, &c.Device))
	require.Equal(t, original.Paths, c.Paths)
	require.Equal(t, original.Index, c.Index)
	require.Equal(t, original.TotalMemory, c.TotalMemory)
	require.Equal(t, original.ComputeCapability, c.ComputeCapability)
	require.Equal(t, original.Replicas, c.Replicas)

	c.Health = pluginapi.Unhealthy
	c.Paths[0] = "/dev/nvidia1"
	c.Topology.Nodes[0].ID = 2
	require.Equal(t, pluginapi.Healthy, original.Health)
	require.Equal(t, []string{"/dev/nvidia0"}, original.Paths)
	require.Equal(t, int64(1), original.Topology.Nodes[0].ID)
}
