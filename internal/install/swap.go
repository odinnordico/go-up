package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

// holdSignals defers SIGINT, SIGTERM and SIGHUP, which would otherwise end the process in the
// middle of a swap (SIGHUP is what a terminal that is closed sends), until the returned
// function is called. That function stops holding and returns the first signal that arrived,
// or nil. Registering a handler is what keeps the default action from running. A signal the
// process started with ignored, as SIGHUP under nohup, is left alone: holding it would install
// a handler for it and report it.
func holdSignals() (release func() os.Signal) {
	var signals []os.Signal
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) {
			signals = append(signals, sig)
		}
	}
	ch := make(chan os.Signal, 1)
	if len(signals) > 0 {
		// Notify with no signals would catch every signal.
		signal.Notify(ch, signals...)
	}
	return func() os.Signal {
		// Stop returns after every signal received so far has been delivered to ch.
		signal.Stop(ch)
		select {
		case sig := <-ch:
			return sig
		default:
			return nil
		}
	}
}

// swap replaces GOROOT with the staged tree and checks the result, undoing the swap when the
// check fails. An empty or recognized GOROOT is moved aside first and deleted once the new
// tree is verified; an empty directory is treated like any other tree so that a rollback gives
// it back exactly as it was.
func (i *archiveInstaller) swap(ctx context.Context, res *ArchiveResult, goroot, staged string, state GOROOTState, opts ArchiveOptions) error {
	var backup string
	if state != GOROOTAbsent {
		backup = backupName(goroot)
		if err := i.move(goroot, backup); err != nil {
			return installFailed("move "+goroot+" aside", err)
		}
	}
	if err := i.move(staged, goroot); err != nil {
		return i.rollback(res, goroot, backup, false, installFailed("move the new tree to "+goroot, err))
	}
	// From here the new tree is in place and has not been checked. A panic in the check, which
	// is the caller's code, must not leave it so: the rollback runs and the panic goes on. If
	// the rollback fails too the backup stays on disk, where FindLeftovers finds it; its path
	// cannot be returned, since there is no return.
	checked := false
	defer func() {
		if !checked {
			_ = i.rollback(res, goroot, backup, true, errCheckPanicked)
		}
	}()
	err := i.verify(ctx, goroot, opts)
	checked = true
	if err != nil {
		return i.rollback(res, goroot, backup, true, err)
	}
	if backup != "" {
		// The new tree has to be on disk before the other copy of go is deleted.
		i.syncDisks()
		if err := i.remove(backup); err != nil {
			res.BackupPath = backup
			res.Warnings = append(res.Warnings, ArchiveWarning{Code: ArchiveWarnBackupNotRemoved, Detail: backup})
		}
	}
	return nil
}

// errCheckPanicked is the reason of the rollback after a panic in the check.
var errCheckPanicked = errors.New("the check of the new tree panicked")

// try calls op, and again after a pause that doubles while it fails, up to i.attempts times.
// Antivirus software and indexers hold files open for a moment on Windows, which makes a rename
// or a removal fail that works a little later; this was written without a Windows system to run
// it on, so it is only tested with injected failures.
func (i *archiveInstaller) try(op func() error) error {
	pause := i.backoff
	for attempt := 1; ; attempt++ {
		err := op()
		if err == nil || attempt >= i.attempts {
			return err
		}
		i.sleep(pause)
		pause *= 2
	}
}

// move renames oldpath to newpath, trying again as try does.
func (i *archiveInstaller) move(oldpath, newpath string) error {
	return i.try(func() error { return i.rename(oldpath, newpath) })
}

// remove deletes path and what is below it, trying again as try does.
func (i *archiveInstaller) remove(path string) error {
	return i.try(func() error { return i.removeAll(path) })
}

// verify runs the installed go and checks that it reports the target version.
func (i *archiveInstaller) verify(ctx context.Context, goroot string, opts ArchiveOptions) error {
	ctx, cancel := context.WithTimeout(ctx, i.verifyTimeout)
	defer cancel()
	reported, err := opts.RunGoVersion(ctx, i.goBinary(goroot))
	if err != nil {
		return fmt.Errorf("%w: run %s: %w", ErrVerificationFailed, i.goBinary(goroot), err)
	}
	if reported = strings.TrimSpace(reported); reported != opts.Version {
		return fmt.Errorf("%w: it reports %q, want %q", ErrVerificationFailed, reported, opts.Version)
	}
	return nil
}

// rollback gives GOROOT back what it held before the swap. newTree says that the new tree is
// at GOROOT and has to be removed first. cause, the reason for the rollback, is returned once
// everything is back. When something cannot be undone the backup is kept and named in the
// error, and the error is ErrRollbackFailed.
func (i *archiveInstaller) rollback(res *ArchiveResult, goroot, backup string, newTree bool, cause error) error {
	var failure error
	if newTree {
		if err := i.remove(goroot); err != nil {
			failure = fmt.Errorf("remove the new tree at %s: %w", goroot, err)
		}
	}
	if failure == nil && backup != "" {
		if err := i.move(backup, goroot); err != nil {
			failure = fmt.Errorf("move %s back to %s: %w", backup, goroot, err)
		}
	}
	if failure == nil {
		return cause
	}
	res.BackupPath = backup
	if backup == "" {
		return fmt.Errorf("%w: %w; the reason was: %w", ErrRollbackFailed, failure, cause)
	}
	return fmt.Errorf("%w: %w; the previous installation is kept at %s; the reason was: %w", ErrRollbackFailed, failure, backup, cause)
}
