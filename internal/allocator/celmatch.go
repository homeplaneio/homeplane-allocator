/*
Copyright 2026 The Homeplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package allocator

import (
	"context"
	"fmt"

	resourceapi "k8s.io/api/resource/v1"
	dracel "k8s.io/dynamic-resource-allocation/cel"
)

// celMatcher evaluates DeviceSelector CEL expressions against published
// devices with the same semantics and environment as the Kubernetes
// scheduler (k8s.io/dynamic-resource-allocation/cel).
type celMatcher struct {
	cache *dracel.Cache
}

func newCELMatcher() *celMatcher {
	return &celMatcher{cache: dracel.NewCache(128, dracel.Features{})}
}

// matches reports whether the device of the given driver satisfies every
// selector. Selectors without a CEL expression are ignored.
func (m *celMatcher) matches(ctx context.Context, driver string, device resourceapi.Device, selectors []resourceapi.DeviceSelector) (bool, error) {
	for _, sel := range selectors {
		if sel.CEL == nil {
			continue
		}
		result := m.cache.GetOrCompile(sel.CEL.Expression)
		if result.Error != nil {
			return false, fmt.Errorf("compile selector %q: %w", sel.CEL.Expression, result.Error)
		}
		ok, _, err := result.DeviceMatches(ctx, dracel.Device{
			Driver:                   driver,
			Attributes:               device.Attributes,
			Capacity:                 device.Capacity,
			AllowMultipleAllocations: device.AllowMultipleAllocations,
		})
		if err != nil {
			return false, fmt.Errorf("evaluate selector %q: %w", sel.CEL.Expression, err)
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}
