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
	"testing"

	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	driver    = "homematic.homeplane.io"
	className = "thermostat.homeplane.io"
)

func boolPtr(b bool) *bool { return &b }

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func deviceClass() *resourceapi.DeviceClass {
	return &resourceapi.DeviceClass{
		ObjectMeta: metav1.ObjectMeta{Name: className},
		Spec: resourceapi.DeviceClassSpec{
			Selectors: []resourceapi.DeviceSelector{{
				CEL: &resourceapi.CELDeviceSelector{
					Expression: `device.attributes["homeplane.io"].kind == "thermostat"`,
				},
			}},
		},
	}
}

func slice(devices ...resourceapi.Device) *resourceapi.ResourceSlice {
	return &resourceapi.ResourceSlice{
		ObjectMeta: metav1.ObjectMeta{Name: "homematic-ccu3-0"},
		Spec: resourceapi.ResourceSliceSpec{
			Driver:   driver,
			Pool:     resourceapi.ResourcePool{Name: "ccu3", Generation: 1, ResourceSliceCount: 1},
			AllNodes: boolPtr(true),
			Devices:  devices,
		},
	}
}

func device(name, kind, address string) resourceapi.Device {
	k, a := kind, address
	return resourceapi.Device{
		Name: name,
		Attributes: map[resourceapi.QualifiedName]resourceapi.DeviceAttribute{
			"homeplane.io/kind":    {StringValue: &k},
			"homeplane.io/address": {StringValue: &a},
		},
	}
}

func claim(name string, selector string) *resourceapi.ResourceClaim {
	c := &resourceapi.ResourceClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "wohnzimmer", UID: types.UID("claim-" + name),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "homeplane.io/v1alpha1",
				Kind:       "Thermostat",
				Name:       "wand",
				UID:        types.UID("xr-uid"),
				Controller: boolPtr(true),
			}},
		},
		Spec: resourceapi.ResourceClaimSpec{
			Devices: resourceapi.DeviceClaim{
				Requests: []resourceapi.DeviceRequest{{
					Name: "device",
					Exactly: &resourceapi.ExactDeviceRequest{
						DeviceClassName: className,
					},
				}},
			},
		},
	}
	if selector != "" {
		c.Spec.Devices.Requests[0].Exactly.Selectors = []resourceapi.DeviceSelector{{
			CEL: &resourceapi.CELDeviceSelector{Expression: selector},
		}}
	}
	return c
}

func reconcilerFor(t *testing.T, objs ...client.Object) *Reconciler {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(newScheme(t)).
		WithObjects(objs...).
		WithStatusSubresource(&resourceapi.ResourceClaim{}).
		Build()
	return &Reconciler{Client: c, cel: newCELMatcher()}
}

func reconcileClaim(t *testing.T, r *Reconciler, name string) *resourceapi.ResourceClaim {
	t.Helper()
	key := types.NamespacedName{Namespace: "wohnzimmer", Name: name}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := &resourceapi.ResourceClaim{}
	if err := r.Get(context.Background(), key, got); err != nil {
		t.Fatalf("Get: %v", err)
	}
	return got
}

func TestAllocatesMatchingDevice(t *testing.T) {
	cl := claim("wand", `device.attributes["homeplane.io"].address == "0003156990B5BC:1"`)
	r := reconcilerFor(t, deviceClass(),
		slice(
			device("0003156990b5bc-ch1", "thermostat", "0003156990B5BC:1"),
			device("002aa2699ce765-ch1", "thermostat", "002AA2699CE765:1"),
		),
		cl,
	)

	got := reconcileClaim(t, r, "wand")
	if got.Status.Allocation == nil {
		t.Fatal("claim not allocated")
	}
	res := got.Status.Allocation.Devices.Results
	if len(res) != 1 || res[0].Device != "0003156990b5bc-ch1" || res[0].Driver != driver || res[0].Pool != "ccu3" || res[0].Request != "device" {
		t.Errorf("allocation results = %+v", res)
	}
	if len(got.Status.ReservedFor) != 1 {
		t.Fatal("reservedFor not set from controller owner")
	}
	rf := got.Status.ReservedFor[0]
	if rf.APIGroup != "homeplane.io" || rf.Resource != "thermostats" || rf.Name != "wand" || rf.UID != types.UID("xr-uid") {
		t.Errorf("reservedFor = %+v", rf)
	}
}

func TestSkipsDevicesInUse(t *testing.T) {
	other := claim("heizung", "")
	other.Status.Allocation = &resourceapi.AllocationResult{
		Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{
				Request: "device", Driver: driver, Pool: "ccu3", Device: "0003156990b5bc-ch1",
			}},
		},
	}
	cl := claim("wand", "")
	r := reconcilerFor(t, deviceClass(),
		slice(
			device("0003156990b5bc-ch1", "thermostat", "0003156990B5BC:1"),
			device("002aa2699ce765-ch1", "thermostat", "002AA2699CE765:1"),
		),
		other, cl,
	)

	got := reconcileClaim(t, r, "wand")
	if got.Status.Allocation == nil {
		t.Fatal("claim not allocated")
	}
	if d := got.Status.Allocation.Devices.Results[0].Device; d != "002aa2699ce765-ch1" {
		t.Errorf("allocated %s, want the free device 002aa2699ce765-ch1", d)
	}
}

func TestNoMatchRequeues(t *testing.T) {
	cl := claim("wand", `device.attributes["homeplane.io"].address == "DOESNOTEXIST:1"`)
	r := reconcilerFor(t, deviceClass(),
		slice(device("0003156990b5bc-ch1", "thermostat", "0003156990B5BC:1")),
		cl,
	)

	key := types.NamespacedName{Namespace: "wohnzimmer", Name: "wand"}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.RequeueAfter != retryInterval {
		t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, retryInterval)
	}
	got := &resourceapi.ResourceClaim{}
	if err := r.Get(context.Background(), key, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Allocation != nil {
		t.Error("claim must stay unallocated when nothing matches")
	}
}

func TestIgnoresAllocatedClaims(t *testing.T) {
	cl := claim("wand", "")
	cl.Status.Allocation = &resourceapi.AllocationResult{
		Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{
				Request: "device", Driver: driver, Pool: "ccu3", Device: "0003156990b5bc-ch1",
			}},
		},
	}
	r := reconcilerFor(t, deviceClass(), slice(device("x-ch1", "thermostat", "X:1")), cl)

	got := reconcileClaim(t, r, "wand")
	if d := got.Status.Allocation.Devices.Results[0].Device; d != "0003156990b5bc-ch1" {
		t.Errorf("existing allocation must not change, got %s", d)
	}
}

// TestStaleGenerationIgnored: only slices of a pool's highest generation may
// be allocated from; devices that vanished from the newest inventory must
// not be picked from stale slices.
func TestStaleGenerationIgnored(t *testing.T) {
	stale := slice(device("gone-ch1", "thermostat", "GONE:1"))
	stale.Name = "homematic-ccu3-stale"
	stale.Spec.Pool.Generation = 1
	fresh := slice(device("0003156990b5bc-ch1", "thermostat", "0003156990B5BC:1"))
	fresh.Spec.Pool.Generation = 2

	cl := claim("wand", `device.attributes["homeplane.io"].address == "GONE:1"`)
	r := reconcilerFor(t, deviceClass(), stale, fresh, cl)

	got := reconcileClaim(t, r, "wand")
	if got.Status.Allocation != nil {
		t.Errorf("allocated from a stale slice: %+v", got.Status.Allocation.Devices.Results)
	}
}

// A claim whose DeviceClass does not exist yet is install ordering (the
// classes and the claims render in the same wave), not a malformed claim:
// it must be retried, not dropped — nothing re-enqueues it when the class
// appears.
func TestMissingDeviceClassRequeues(t *testing.T) {
	cl := claim("wand", "")
	r := reconcilerFor(t,
		slice(device("0003156990b5bc-ch1", "thermostat", "0003156990B5BC:1")),
		cl, // no deviceClass()
	)

	key := types.NamespacedName{Namespace: "wohnzimmer", Name: "wand"}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if res.RequeueAfter != retryInterval {
		t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, retryInterval)
	}
	got := &resourceapi.ResourceClaim{}
	if err := r.Get(context.Background(), key, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Allocation != nil {
		t.Error("claim must stay unallocated while the DeviceClass is missing")
	}
}
