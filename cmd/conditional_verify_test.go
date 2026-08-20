package main

import "testing"

// shouldVerifyWithGuide governs whether ApplyAndCheck spends its second
// guide call (a real, measured cost - see the Opus runs in README.md,
// where verifyWithGuide's call was part of every task's total). These
// tests cover the three branches the conditional-verify change specifies:
// skip when the project's own checks passed cleanly, run when they failed,
// run when there were no checks to run at all.

func TestShouldVerifyWithGuide_SkipsWhenChecksPassedCleanly(t *testing.T) {
	// Branch 1: DetectVerify found commands, and they passed after the
	// edit - the project's own build/test is stronger evidence than the
	// guide's opinion on a diff, so the second guide call is skippable.
	if shouldVerifyWithGuide(true, true) {
		t.Error("expected verify to be skipped when the project's own checks passed cleanly")
	}
}

func TestShouldVerifyWithGuide_RunsWhenChecksFailed(t *testing.T) {
	// Branch 2: DetectVerify found commands, but they did NOT pass cleanly
	// (pre-existing failure the retry loop broke out on, or a fix the local
	// retry budget could not reach before ApplyAndCheck returns here at
	// all). Nothing has confirmed the change is good, so ask the guide.
	if !shouldVerifyWithGuide(true, false) {
		t.Error("expected verify to run when the project's checks did not pass cleanly")
	}
}

func TestShouldVerifyWithGuide_RunsWhenNoVerifyCommandsDetected(t *testing.T) {
	// Branch 3: DetectVerify found nothing at all (no go.mod/package.json/
	// etc., or a project type it does not recognise) - there is no
	// alternative confirmation, so the guide check is the only check.
	if !shouldVerifyWithGuide(false, false) {
		t.Error("expected verify to run when no verify commands were detected")
	}
	// verifyCleanly is meaningless when there were no commands to run at
	// all (it can never legitimately be true in that case, since nothing
	// ran) - but the function must not depend on that invariant holding to
	// give the right answer; hadVerifyCmds=false alone must always win.
	if !shouldVerifyWithGuide(false, true) {
		t.Error("expected hadVerifyCmds=false to force a guide check regardless of verifyCleanly")
	}
}
