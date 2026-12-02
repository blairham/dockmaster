// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package views

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// TestTableUpFromBottomKeepsLastRow is #87: with more rows than fit, going
// to the bottom and pressing up scrolled the last row off screen, because
// bubbles' table.MoveUp clamped the viewport offset against the rows it had
// rendered before the move (charmbracelet/bubbles#1053, fixed in v2.2.2).
func TestTableUpFromBottomKeepsLastRow(t *testing.T) {
	const n = 40
	cmds := make([]Command, n)
	for i := range cmds {
		cmds[i] = Command{Name: fmt.Sprintf("cmd%02d", i), Kind: CommandKindCommand}
	}
	v := NewAliasesView(cmds)
	v.Resize(120, 10)

	last := fmt.Sprintf("cmd%02d", n-1)
	v.UpdateTable(tea.KeyPressMsg{Code: 'G', Text: "G"})
	if c, _ := v.Selected(); c.Name != last {
		t.Fatalf("G selected %q, want %q", c.Name, last)
	}
	if !strings.Contains(v.View(), last) {
		t.Fatalf("after G the last row %q is not on screen", last)
	}

	v.UpdateTable(tea.KeyPressMsg{Code: tea.KeyUp})
	if c, _ := v.Selected(); c.Name != fmt.Sprintf("cmd%02d", n-2) {
		t.Fatalf("up selected %q, want cmd%02d", c.Name, n-2)
	}
	if !strings.Contains(v.View(), last) {
		t.Errorf("after G then up the last row %q scrolled off screen:\n%s", last, v.View())
	}
}
