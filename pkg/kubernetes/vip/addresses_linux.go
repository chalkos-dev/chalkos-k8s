package vip

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	k8s "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes"
	knode "github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/node"
	"github.com/chalkos-dev/chalkos-k8s/pkg/kubernetes/nodeip"
)

// announceSpacing is the time between the announcements of an added address.
const announceSpacing = time.Second

// addresses are the cluster's VIPs on this node. Each is on the interface set in the cluster. In l2
// mode without one, it is on the interface with the node's address of its family.
type addresses struct {
	addrs []Address
	// add, announce and remove change the node's interfaces and inform its neighbours. present
	// checks the interfaces. Tests replace all of them.
	add      func(Address) (bool, error)
	announce func(Address) error
	remove   func(Address) error
	present  func(Address) (bool, error)
	// announcements is how often an added address is announced, with announceSpacing in between, so
	// that neighbours that missed the first announcement still learn of it. It is 0 for a routed
	// VIP.
	announcements int

	mu sync.Mutex
	// releases counts the releases. A new release stops the announcements that started before it.
	releases int
}

func newAddresses(addrs []Address, announcements int) *addresses {
	return &addresses{addrs: addrs, add: Add, announce: Announce, remove: Remove, present: Present, announcements: announcements}
}

// Acquire adds the addresses that are missing. It announces only those it added, unless
// announcements is 0. The others were already announced when they were added.
func (a *addresses) Acquire() error {
	var errs []error
	var added []Address
	for _, addr := range a.addrs {
		ok, err := a.add(addr)
		if err != nil {
			errs = append(errs, err)
		} else if ok {
			added = append(added, addr)
		}
	}
	if len(added) == 0 || a.announcements == 0 {
		return errors.Join(errs...)
	}
	a.mu.Lock()
	releases := a.releases
	errs = append(errs, a.announceLocked(added))
	a.mu.Unlock()
	go func() {
		for range a.announcements - 1 {
			time.Sleep(announceSpacing)
			a.mu.Lock()
			if a.releases != releases {
				a.mu.Unlock()
				return
			}
			err := a.announceLocked(added)
			a.mu.Unlock()
			if err != nil {
				log.Printf("kubernetes: %v", err)
			}
		}
	}()
	return errors.Join(errs...)
}

func (a *addresses) announceLocked(addrs []Address) error {
	var errs []error
	for _, addr := range addrs {
		errs = append(errs, a.announce(addr))
	}
	return errors.Join(errs...)
}

// Release stops the announcements, removes the addresses and checks that they are gone. After an
// error the node may still have some of them.
func (a *addresses) Release() error {
	a.mu.Lock()
	a.releases++
	a.mu.Unlock()
	var errs []error
	for _, addr := range a.addrs {
		if err := a.remove(addr); err != nil {
			errs = append(errs, err)
			continue
		}
		present, err := a.present(addr)
		if err != nil {
			errs = append(errs, err)
		} else if present {
			errs = append(errs, fmt.Errorf("%s is still there after its removal", addr))
		}
	}
	return errors.Join(errs...)
}

// NodeAddresses finds the interfaces of the cluster's VIPs on this node. A routed VIP uses the
// interface set in the cluster. An l2 VIP is announced three times, one second apart.
func NodeAddresses(c k8s.Cluster, s knode.State) (Holder, error) {
	vips := c.VIPAddresses()
	announcements := 3
	if c.VIP.Mode == k8s.VIPModeRouted {
		if c.VIP.Interface == "" {
			return nil, errors.New("the Cluster's VIP is routed, but the node names no vip.interface to add it to")
		}
		announcements = 0
	}
	var held []Address
	if c.VIP.Interface != "" {
		for _, ip := range vips {
			held = append(held, Address{IP: ip, Interface: c.VIP.Interface})
		}
		return newAddresses(held, announcements), nil
	}
	ips, err := s.ReadNodeIPs()
	if err != nil {
		return nil, err
	}
	system, err := nodeip.SystemAddresses()
	if err != nil {
		return nil, err
	}
	for _, ip := range vips {
		i := slices.IndexFunc(system, func(a nodeip.Address) bool {
			if nodeip.FamilyOf(a.IP) != nodeip.FamilyOf(ip) {
				return false
			}
			return slices.Contains(ips, a.IP)
		})
		if i < 0 {
			return nil, fmt.Errorf("the node has no %s address for the VIP %s", nodeip.FamilyOf(ip), ip)
		}
		held = append(held, Address{IP: ip, Interface: system[i].Interface})
	}
	return newAddresses(held, announcements), nil
}
