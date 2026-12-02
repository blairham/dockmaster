// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"strings"
	"testing"
)

// TestCommandBarShowsWholeCompletion: bubbles v2.2.2 cuts the inline
// completion to the textinput's Width minus what is typed, so a bar built
// with no width showed only the character under the cursor. The frame
// clips the bar to the terminal whatever its Width, so the width only has
// to be at least the char limit.
func TestCommandBarShowsWholeCompletion(t *testing.T) {
	a := newTestApp(t)
	a.aliases = map[string]string{"zzpostgres": "containers /postgres"}
	step(a, key(":"))
	typeText(a, "zz")
	if frame := render(a); !strings.Contains(frame, "zzpostgres") {
		t.Errorf("the bar does not show the whole completion:\n%s", frame)
	}
}
