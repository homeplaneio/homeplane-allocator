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

// Package allocator allocates ResourceClaims whose consumer is a Homeplane
// XR instead of a pod. The kube-scheduler only allocates claims referenced
// by pods, so device claims composed from XRs would stay pending forever
// without this controller.
//
// The MVP allocator is deliberately small: it handles exactly one `exactly`
// request per claim, pools published with allNodes (network devices), and
// count 1 — the shape function-home-compose produces.
package allocator

import (
	"context"
	"fmt"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const retryInterval = 30 * time.Second

// Setup registers the allocator with the manager.
func Setup(mgr ctrl.Manager) error {
	r := &Reconciler{
		Client: mgr.GetClient(),
		cel:    newCELMatcher(),
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("homeplane-allocator").
		For(&resourceapi.ResourceClaim{}).
		Watches(&resourceapi.ResourceSlice{}, handler.EnqueueRequestsFromMapFunc(r.mapSliceToClaims)).
		Complete(r)
}

// Reconciler allocates unallocated ResourceClaims against published
// ResourceSlices.
type Reconciler struct {
	client.Client
	cel *celMatcher
}

// mapSliceToClaims re-queues every unallocated claim when slices change, so
// claims created before their device was published get allocated as soon as
// it appears.
func (r *Reconciler) mapSliceToClaims(ctx context.Context, _ client.Object) []reconcile.Request {
	claims := &resourceapi.ResourceClaimList{}
	if err := r.List(ctx, claims); err != nil {
		return nil
	}
	var out []reconcile.Request
	for i := range claims.Items {
		c := &claims.Items[i]
		if c.Status.Allocation == nil && c.DeletionTimestamp.IsZero() {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(c)})
		}
	}
	return out
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	claim := &resourceapi.ResourceClaim{}
	if err := r.Get(ctx, req.NamespacedName, claim); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if claim.Status.Allocation != nil || !claim.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	request, selectors, err := r.claimRequest(ctx, claim)
	switch {
	case apierrors.IsNotFound(err):
		// The DeviceClass is not there (yet). That's install ordering —
		// the classes and the claims render in the same reconcile wave —
		// not a malformed claim, and nothing re-enqueues the claim when
		// the class appears, so dropping it here would strand it pending
		// forever. Retry instead.
		log.Info("waiting for DeviceClass", "claim", req.NamespacedName, "reason", err.Error())
		return ctrl.Result{RequeueAfter: retryInterval}, nil
	case err != nil:
		// Unsupported or misconfigured claim shape: log and leave it
		// alone rather than hot-looping.
		log.Info("skipping claim", "claim", req.NamespacedName, "reason", err.Error())
		return ctrl.Result{}, nil
	}

	driver, pool, device, err := r.findDevice(ctx, selectors)
	if err != nil {
		return ctrl.Result{}, err
	}
	if device == "" {
		// The device may not be published (yet): slices also trigger
		// reconciles, the requeue is a safety net.
		return ctrl.Result{RequeueAfter: retryInterval}, nil
	}

	claim.Status.Allocation = &resourceapi.AllocationResult{
		Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{
				Request: request,
				Driver:  driver,
				Pool:    pool,
				Device:  device,
			}},
		},
		// Nil node selector: network devices are available everywhere.
	}
	if ref := consumerFromOwner(claim); ref != nil {
		claim.Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{*ref}
	}

	if err := r.Status().Update(ctx, claim); err != nil {
		return ctrl.Result{}, fmt.Errorf("cannot update claim status: %w", err)
	}
	log.Info("allocated", "claim", req.NamespacedName, "driver", driver, "pool", pool, "device", device)
	return ctrl.Result{}, nil
}

// claimRequest validates the claim shape and returns the request name and
// the combined selectors (device class first, then request).
func (r *Reconciler) claimRequest(ctx context.Context, claim *resourceapi.ResourceClaim) (string, []resourceapi.DeviceSelector, error) {
	if len(claim.Spec.Devices.Requests) != 1 {
		return "", nil, fmt.Errorf("want exactly 1 device request, got %d", len(claim.Spec.Devices.Requests))
	}
	req := claim.Spec.Devices.Requests[0]
	if req.Exactly == nil {
		return "", nil, fmt.Errorf("request %q has no exactly", req.Name)
	}
	if req.Exactly.Count > 1 {
		return "", nil, fmt.Errorf("request %q: count %d not supported", req.Name, req.Exactly.Count)
	}

	var selectors []resourceapi.DeviceSelector
	if name := req.Exactly.DeviceClassName; name != "" {
		class := &resourceapi.DeviceClass{}
		if err := r.Get(ctx, types.NamespacedName{Name: name}, class); err != nil {
			return "", nil, fmt.Errorf("cannot get DeviceClass %s: %w", name, err)
		}
		selectors = append(selectors, class.Spec.Selectors...)
	}
	selectors = append(selectors, req.Exactly.Selectors...)
	return req.Name, selectors, nil
}

// findDevice returns the first published, unallocated device matching all
// selectors. Only allNodes pools are considered; per pool only the slices of
// the highest generation count.
func (r *Reconciler) findDevice(ctx context.Context, selectors []resourceapi.DeviceSelector) (driver, pool, device string, err error) {
	slices := &resourceapi.ResourceSliceList{}
	if err := r.List(ctx, slices); err != nil {
		return "", "", "", fmt.Errorf("cannot list ResourceSlices: %w", err)
	}

	latest := map[string]int64{}
	for i := range slices.Items {
		s := &slices.Items[i]
		key := s.Spec.Driver + "/" + s.Spec.Pool.Name
		if g := s.Spec.Pool.Generation; g > latest[key] {
			latest[key] = g
		}
	}

	inUse, err := r.allocatedDevices(ctx)
	if err != nil {
		return "", "", "", err
	}

	for i := range slices.Items {
		s := &slices.Items[i]
		if s.Spec.AllNodes == nil || !*s.Spec.AllNodes {
			continue
		}
		if s.Spec.Pool.Generation != latest[s.Spec.Driver+"/"+s.Spec.Pool.Name] {
			continue
		}
		for _, d := range s.Spec.Devices {
			if inUse[deviceKey(s.Spec.Driver, s.Spec.Pool.Name, d.Name)] {
				continue
			}
			ok, err := r.cel.matches(ctx, s.Spec.Driver, d, selectors)
			if err != nil {
				return "", "", "", err
			}
			if ok {
				return s.Spec.Driver, s.Spec.Pool.Name, d.Name, nil
			}
		}
	}
	return "", "", "", nil
}

// allocatedDevices builds the set of devices already allocated to any claim.
func (r *Reconciler) allocatedDevices(ctx context.Context) (map[string]bool, error) {
	claims := &resourceapi.ResourceClaimList{}
	if err := r.List(ctx, claims); err != nil {
		return nil, fmt.Errorf("cannot list ResourceClaims: %w", err)
	}
	inUse := map[string]bool{}
	for i := range claims.Items {
		c := &claims.Items[i]
		if c.Status.Allocation == nil {
			continue
		}
		for _, res := range c.Status.Allocation.Devices.Results {
			inUse[deviceKey(res.Driver, res.Pool, res.Device)] = true
		}
	}
	return inUse, nil
}

func deviceKey(driver, pool, device string) string {
	return driver + "/" + pool + "/" + device
}

// consumerFromOwner derives the reservedFor consumer from the claim's
// controller owner reference — for composed claims that is the XR. The
// resource name is the naive lowercase plural of the kind, which holds for
// every Homeplane XR kind.
func consumerFromOwner(claim *resourceapi.ResourceClaim) *resourceapi.ResourceClaimConsumerReference {
	owner := metav1.GetControllerOf(claim)
	if owner == nil {
		return nil
	}
	group := owner.APIVersion
	if i := strings.Index(group, "/"); i >= 0 {
		group = group[:i]
	} else {
		group = "" // core group
	}
	return &resourceapi.ResourceClaimConsumerReference{
		APIGroup: group,
		Resource: strings.ToLower(owner.Kind) + "s",
		Name:     owner.Name,
		UID:      owner.UID,
	}
}
