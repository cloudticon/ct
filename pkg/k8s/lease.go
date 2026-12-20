package k8s

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/cloudticon/ct/pkg/diag"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A Lease per release keeps two ct runs (a laptop and CI, two CI jobs) from
// applying or deleting the same release at once. A crashed run blocks the
// next one for at most leaseDuration.
var (
	leaseDuration = 2 * time.Minute
	leaseRenew    = 40 * time.Second
)

func leaseName(release string) string { return "ct-release-" + release }

func (c *client) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

var (
	holderOnce sync.Once
	holderID   string
)

// holderIdentity names this ct process: host, pid and a random suffix.
func (c *client) holderIdentity() string {
	if c.holder != "" {
		return c.holder
	}
	holderOnce.Do(func() {
		host, _ := os.Hostname()
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		holderID = fmt.Sprintf("ct-%s-%d-%s", host, os.Getpid(), hex.EncodeToString(b))
	})
	return holderID
}

// acquireLease takes the release's Lease in namespace ns, renews it in the
// background, and returns the function that stops renewing and gives it up.
// A Lease another holder renewed within its duration fails with
// release-locked. When the namespace does not exist yet (a first install
// that creates it) there is nothing to protect and no Lease is taken.
func acquireLease(ctx context.Context, c *client, ns, release string) (func(), error) {
	noop := func() {}
	if c.Coordination == nil {
		return noop, nil
	}
	leases := c.Coordination.Leases(ns)
	me := c.holderIdentity()
	name := leaseName(release)
	now := metav1.NewMicroTime(c.clock())
	seconds := int32(leaseDuration / time.Second)

	existing, err := leases.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		_, err = leases.Create(ctx, &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{
				managedByLabelKey: managedByLabelVal, instanceLabelKey: release,
			}},
			Spec: coordinationv1.LeaseSpec{HolderIdentity: &me, LeaseDurationSeconds: &seconds, AcquireTime: &now, RenewTime: &now},
		}, metav1.CreateOptions{})
		if apierrors.IsNotFound(err) {
			log.Printf("namespace %s does not exist yet: applying without a release lock", ns)
			return noop, nil
		}
		if apierrors.IsAlreadyExists(err) {
			return nil, lockedError(release, ns, "another ct run", time.Time{})
		}
		if err != nil {
			return nil, fmt.Errorf("taking the release lock: %w", err)
		}
	case err != nil:
		return nil, fmt.Errorf("reading the release lock: %w", err)
	default:
		if holder, until, held := leaseHeld(existing, me, c.clock()); held {
			return nil, lockedError(release, ns, holder, until)
		}
		taken := existing.DeepCopy()
		taken.Spec.HolderIdentity, taken.Spec.LeaseDurationSeconds = &me, &seconds
		taken.Spec.AcquireTime, taken.Spec.RenewTime = &now, &now
		if _, err := leases.Update(ctx, taken, metav1.UpdateOptions{}); err != nil {
			if apierrors.IsConflict(err) {
				return nil, lockedError(release, ns, "another ct run", time.Time{})
			}
			return nil, fmt.Errorf("taking the release lock: %w", err)
		}
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(leaseRenew)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				renewLease(context.Background(), c, ns, name, me)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			releaseLease(context.Background(), c, ns, name, me)
		})
	}, nil
}

// leaseHeld reports whether someone other than me holds l and until when.
func leaseHeld(l *coordinationv1.Lease, me string, now time.Time) (string, time.Time, bool) {
	if l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity == "" || *l.Spec.HolderIdentity == me {
		return "", time.Time{}, false
	}
	if l.Spec.RenewTime == nil || l.Spec.LeaseDurationSeconds == nil {
		return "", time.Time{}, false
	}
	until := l.Spec.RenewTime.Add(time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second)
	if !now.Before(until) {
		return "", time.Time{}, false
	}
	return *l.Spec.HolderIdentity, until, true
}

func renewLease(ctx context.Context, c *client, ns, name, me string) {
	l, err := c.Coordination.Leases(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil || l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity != me {
		return
	}
	now := metav1.NewMicroTime(c.clock())
	l.Spec.RenewTime = &now
	_, _ = c.Coordination.Leases(ns).Update(ctx, l, metav1.UpdateOptions{})
}

// releaseLease deletes the Lease if this process still holds it.
func releaseLease(ctx context.Context, c *client, ns, name, me string) {
	l, err := c.Coordination.Leases(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil || l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity != me {
		return
	}
	rv := l.ResourceVersion
	_ = c.Coordination.Leases(ns).Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{ResourceVersion: &rv}})
}

func lockedError(release, ns, holder string, until time.Time) error {
	msg := fmt.Sprintf("release %s is locked by %s", release, holder)
	if !until.IsZero() {
		msg += fmt.Sprintf(" until %s", until.UTC().Format(time.RFC3339))
	}
	return diag.List{{
		Code:    diag.CodeReleaseLocked,
		Message: msg,
		Hint: fmt.Sprintf("another ct is applying or deleting this release; wait for it to finish (the lock expires %v after its last renewal), or delete the Lease %s in namespace %s if that run is gone",
			leaseDuration, leaseName(release), ns),
	}}
}
