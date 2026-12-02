// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Instance statuses that the waits act on.
const (
	StatusRunning  = "RUNNING"
	StatusFailed   = "FAILED"
	StatusDeleting = "DELETING"
)

// maxTransientErrors is the number of failed describe calls in a row that a wait tolerates.
const maxTransientErrors = 5

// WaitOptions tunes a wait.
type WaitOptions struct {
	// Interval is the time between two describe calls. It is 15 seconds when zero.
	Interval time.Duration
	// ModifiedBefore is the instance's last modification time before an update. The wait
	// then ignores a RUNNING status until the instance shows that the update started.
	ModifiedBefore string
	// StartGrace is how long a wait after an update accepts an unchanged RUNNING
	// instance before it treats the update as applied. It is 2 minutes when zero.
	StartGrace time.Duration
}

func (w WaitOptions) interval() time.Duration {
	if w.Interval <= 0 {
		return 15 * time.Second
	}
	return w.Interval
}

// WaitRunning polls the instance until it is RUNNING and returns it. It fails when the
// instance reaches FAILED or disappears, or when ctx ends.
func (c *Client) WaitRunning(ctx context.Context, o *Offering, subscriptionID, id string, opts WaitOptions) (*Instance, error) {
	grace := opts.StartGrace
	if grace <= 0 {
		grace = 2 * time.Minute
	}
	start := time.Now()
	started := opts.ModifiedBefore == ""
	errs := 0
	last := ""
	for {
		inst, err := c.DescribeInstance(ctx, o, subscriptionID, id)
		switch {
		case IsNotFound(err):
			return nil, fmt.Errorf("the instance %s disappeared while waiting for it to be RUNNING", id)
		case err != nil:
			errs++
			if errs >= maxTransientErrors {
				return nil, err
			}
		default:
			errs = 0
			last = inst.Status
			status := strings.ToUpper(inst.Status)
			if !started && (status != StatusRunning || inst.LastModifiedAt != opts.ModifiedBefore || time.Since(start) > grace) {
				started = true
			}
			if started && status == StatusRunning {
				return inst, nil
			}
			if status == StatusFailed {
				return inst, fmt.Errorf("the instance %s is FAILED; see its events and workflow in the customer portal", id)
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("timed out waiting for the instance %s to be RUNNING (last status %q): %w", id, last, ctx.Err())
		case <-time.After(opts.interval()):
		}
	}
}

// WaitDeleted polls the instance until it no longer exists.
func (c *Client) WaitDeleted(ctx context.Context, o *Offering, subscriptionID, id string, opts WaitOptions) error {
	errs := 0
	last := ""
	deleting := false
	for {
		inst, err := c.DescribeInstance(ctx, o, subscriptionID, id)
		switch {
		case IsNotFound(err):
			return nil
		case err != nil:
			errs++
			if errs >= maxTransientErrors {
				return err
			}
		default:
			errs = 0
			last = inst.Status
			if strings.EqualFold(inst.Status, "DELETED") {
				return nil
			}
			if strings.EqualFold(inst.Status, StatusDeleting) {
				deleting = true
			}
			if deleting && strings.EqualFold(inst.Status, StatusFailed) {
				return fmt.Errorf("the deletion of the instance %s FAILED; see its events in the customer portal", id)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for the instance %s to be deleted (last status %q): %w", id, last, ctx.Err())
		case <-time.After(opts.interval()):
		}
	}
}
