// Copyright 2026 Jochen Voss <voss@seehuhn.de>
// SPDX-License-Identifier: BSD-3-Clause

package oc

import (
	"testing"

	"golang.org/x/text/language"
	"seehuhn.de/go/pdf"
)

func TestDefaultState(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}
	g3 := &Group{Name: pdf.Text("Group 3")}
	allGroups := []*Group{g1, g2, g3}

	t.Run("base_state_on", func(t *testing.T) {
		c := &Configuration{BaseState: BaseStateON}
		state := c.DefaultState(allGroups, nil)
		for _, g := range allGroups {
			if !state.IsOn(g) {
				t.Errorf("expected %s to be ON", g.Name)
			}
		}
	})

	t.Run("base_state_off", func(t *testing.T) {
		c := &Configuration{BaseState: BaseStateOFF}
		state := c.DefaultState(allGroups, nil)
		for _, g := range allGroups {
			if state.IsOn(g) {
				t.Errorf("expected %s to be OFF", g.Name)
			}
		}
	})

	t.Run("default_base_state", func(t *testing.T) {
		c := &Configuration{}
		state := c.DefaultState(allGroups, nil)
		for _, g := range allGroups {
			if !state.IsOn(g) {
				t.Errorf("expected %s to be ON (default)", g.Name)
			}
		}
	})

	t.Run("off_with_on_override", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateOFF,
			ON:        []*Group{g1, g3},
		}
		state := c.DefaultState(allGroups, nil)
		if !state.IsOn(g1) {
			t.Error("expected g1 to be ON")
		}
		if state.IsOn(g2) {
			t.Error("expected g2 to be OFF")
		}
		if !state.IsOn(g3) {
			t.Error("expected g3 to be ON")
		}
	})

	t.Run("on_with_off_override", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateON,
			OFF:       []*Group{g2},
		}
		state := c.DefaultState(allGroups, nil)
		if !state.IsOn(g1) {
			t.Error("expected g1 to be ON")
		}
		if state.IsOn(g2) {
			t.Error("expected g2 to be OFF")
		}
		if !state.IsOn(g3) {
			t.Error("expected g3 to be ON")
		}
	})

	t.Run("with_as_view_state", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("Viewable"),
			Usage: &Usage{
				View: &UsageView{ViewState: StateOFF},
			},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{
				{
					Event:    EventView,
					OCGs:     []*Group{g},
					Category: []Category{CategoryView},
				},
			},
		}
		state := c.DefaultState([]*Group{g}, nil).Effective(nil)
		if state.IsOn(g) {
			t.Error("expected group to be OFF due to ViewState=false")
		}
	})

	t.Run("with_as_print_state", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("Printable"),
			Usage: &Usage{
				Print: &UsagePrint{PrintState: StateON},
			},
		}
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{
				{
					Event:    EventPrint,
					OCGs:     []*Group{g},
					Category: []Category{CategoryPrint},
				},
			},
		}
		state := c.DefaultState([]*Group{g}, nil).EffectiveForPrint(nil)
		if !state.IsOn(g) {
			t.Error("expected group to be ON due to PrintState=true")
		}
	})

	t.Run("as_wrong_event_ignored", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("Printable"),
			Usage: &Usage{
				Print: &UsagePrint{PrintState: StateON},
			},
		}
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{
				{
					Event:    EventPrint,
					OCGs:     []*Group{g},
					Category: []Category{CategoryPrint},
				},
			},
		}
		// ask for View event, should not match Print AS entry
		state := c.DefaultState([]*Group{g}, nil).Effective(nil)
		if state.IsOn(g) {
			t.Error("expected group to remain OFF (wrong event)")
		}
	})

	t.Run("as_no_usage", func(t *testing.T) {
		// group without usage should not be affected by AS
		g := &Group{Name: pdf.Text("NoUsage")}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{
				{
					Event:    EventView,
					OCGs:     []*Group{g},
					Category: []Category{CategoryView},
				},
			},
		}
		state := c.DefaultState([]*Group{g}, nil).Effective(nil)
		if !state.IsOn(g) {
			t.Error("expected group to remain ON (no usage)")
		}
	})

	t.Run("as_multiple_categories_all_on", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("Both"),
			Usage: &Usage{
				View:   &UsageView{ViewState: StateON},
				Export: &UsageExport{ExportState: StateON},
			},
		}
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{
				{
					Event:    EventView,
					OCGs:     []*Group{g},
					Category: []Category{CategoryView, CategoryExport},
				},
			},
		}
		state := c.DefaultState([]*Group{g}, nil).Effective(nil)
		if !state.IsOn(g) {
			t.Error("expected group to be ON (both categories ON)")
		}
	})

	t.Run("as_multiple_categories_one_off", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("Mixed"),
			Usage: &Usage{
				View:   &UsageView{ViewState: StateON},
				Export: &UsageExport{ExportState: StateOFF},
			},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{
				{
					Event:    EventView,
					OCGs:     []*Group{g},
					Category: []Category{CategoryView, CategoryExport},
				},
			},
		}
		state := c.DefaultState([]*Group{g}, nil).Effective(nil)
		if state.IsOn(g) {
			t.Error("expected group to be OFF (one category OFF)")
		}
	})
}

func TestIntentOverlaps(t *testing.T) {
	tests := []struct {
		name         string
		groupIntent  []pdf.Name
		configIntent []pdf.Name
		want         bool
	}{
		{
			name: "both default to View",
			want: true,
		},
		{
			name:        "group View, config default View",
			groupIntent: []pdf.Name{"View"},
			want:        true,
		},
		{
			name:         "group View, config Design",
			groupIntent:  []pdf.Name{"View"},
			configIntent: []pdf.Name{"Design"},
			want:         false,
		},
		{
			name:         "group Design, config View",
			groupIntent:  []pdf.Name{"Design"},
			configIntent: []pdf.Name{"View"},
			want:         false,
		},
		{
			name:         "config All matches everything",
			groupIntent:  []pdf.Name{"Design"},
			configIntent: []pdf.Name{"All"},
			want:         true,
		},
		{
			name:         "config All matches default View",
			configIntent: []pdf.Name{"All"},
			want:         true,
		},
		{
			name:         "multi-intent group, one matches",
			groupIntent:  []pdf.Name{"View", "Design"},
			configIntent: []pdf.Name{"Design"},
			want:         true,
		},
		{
			name:         "multi-intent config, one matches",
			groupIntent:  []pdf.Name{"Design"},
			configIntent: []pdf.Name{"View", "Design"},
			want:         true,
		},
		{
			name:         "no overlap",
			groupIntent:  []pdf.Name{"Design"},
			configIntent: []pdf.Name{"Print"},
			want:         false,
		},
		{
			name:         "explicit empty config intent",
			groupIntent:  []pdf.Name{"View"},
			configIntent: []pdf.Name{},
			want:         false,
		},
		{
			name:         "explicit empty config, default group",
			configIntent: []pdf.Name{},
			want:         false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := intentOverlaps(tc.groupIntent, tc.configIntent)
			if got != tc.want {
				t.Errorf("intentOverlaps(%v, %v) = %v, want %v",
					tc.groupIntent, tc.configIntent, got, tc.want)
			}
		})
	}
}

func TestIntentFiltering(t *testing.T) {
	viewGroup := &Group{Name: pdf.Text("ViewLayer"), Intent: []pdf.Name{"View"}}
	designGroup := &Group{Name: pdf.Text("DesignLayer"), Intent: []pdf.Name{"Design"}}
	allGroups := []*Group{viewGroup, designGroup}

	t.Run("view_config_includes_view_group", func(t *testing.T) {
		c := &Configuration{Intent: []pdf.Name{"View"}}
		state := c.DefaultState(allGroups, nil)
		if !state.Participates(viewGroup) {
			t.Error("expected View group to participate in View config")
		}
		if state.Participates(designGroup) {
			t.Error("expected Design group to not participate in View config")
		}
	})

	t.Run("design_group_excluded_from_view_config", func(t *testing.T) {
		c := &Configuration{Intent: []pdf.Name{"View"}}
		state := c.DefaultState(allGroups, nil)
		// non-participating groups are always visible
		if !state.IsOn(designGroup) {
			t.Error("expected non-participating Design group to be visible")
		}
	})

	t.Run("all_config_includes_all_groups", func(t *testing.T) {
		c := &Configuration{Intent: []pdf.Name{"All"}}
		state := c.DefaultState(allGroups, nil)
		if !state.Participates(viewGroup) {
			t.Error("expected View group to participate in All config")
		}
		if !state.Participates(designGroup) {
			t.Error("expected Design group to participate in All config")
		}
	})

	t.Run("default_config_intent", func(t *testing.T) {
		// empty config intent defaults to ["View"]
		c := &Configuration{}
		state := c.DefaultState(allGroups, nil)
		if !state.Participates(viewGroup) {
			t.Error("expected View group to participate in default config")
		}
		if state.Participates(designGroup) {
			t.Error("expected Design group to not participate in default config")
		}
	})

	t.Run("mixed_intent_groups", func(t *testing.T) {
		mixedGroup := &Group{Name: pdf.Text("Mixed"), Intent: []pdf.Name{"View", "Design"}}
		c := &Configuration{Intent: []pdf.Name{"Design"}}
		state := c.DefaultState([]*Group{viewGroup, designGroup, mixedGroup}, nil)
		if state.Participates(viewGroup) {
			t.Error("expected View-only group to not participate in Design config")
		}
		if !state.Participates(designGroup) {
			t.Error("expected Design group to participate in Design config")
		}
		if !state.Participates(mixedGroup) {
			t.Error("expected mixed-intent group to participate in Design config")
		}
	})

	t.Run("explicit_empty_intent_all_visible", func(t *testing.T) {
		// per spec 8.11.2.3: explicit empty Intent array means no groups
		// participate, so all content is visible
		c := &Configuration{Intent: []pdf.Name{}}
		state := c.DefaultState(allGroups, nil)
		for _, g := range allGroups {
			if state.Participates(g) {
				t.Errorf("expected %s to not participate with empty Intent", g.Name)
			}
			if !state.IsOn(g) {
				t.Errorf("expected %s to be visible with empty Intent", g.Name)
			}
		}
	})

	t.Run("nil_intent_defaults_to_view", func(t *testing.T) {
		// nil Intent (absent from PDF) defaults to "View"
		c := &Configuration{Intent: nil}
		state := c.DefaultState(allGroups, nil)
		if !state.Participates(viewGroup) {
			t.Error("expected View group to participate with nil Intent")
		}
		if state.Participates(designGroup) {
			t.Error("expected Design group to not participate with nil Intent")
		}
	})
}

func TestDefaultStateASAndSemantics(t *testing.T) {
	// per spec 8.11.4.4: "If a given optional content group appears in more
	// than one OCGs array, its state shall be ON only if all categories in
	// all the usage application dictionaries it appears in have a state of ON."
	g := &Group{
		Name: pdf.Text("Multi-AS"),
		Usage: &Usage{
			View:   &UsageView{ViewState: StateON},
			Export: &UsageExport{ExportState: StateOFF},
		},
	}

	t.Run("and_semantics_mixed", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{
				{
					Event:    EventView,
					OCGs:     []*Group{g},
					Category: []Category{CategoryView},
				},
				{
					Event:    EventView,
					OCGs:     []*Group{g},
					Category: []Category{CategoryExport},
				},
			},
		}
		state := c.DefaultState([]*Group{g}, nil).Effective(nil)
		// View says ON, Export says OFF → AND → OFF
		if state.IsOn(g) {
			t.Error("expected group to be OFF (AND of ON and OFF)")
		}
	})

	t.Run("and_semantics_all_on", func(t *testing.T) {
		gBoth := &Group{
			Name: pdf.Text("BothOn"),
			Usage: &Usage{
				View:   &UsageView{ViewState: StateON},
				Export: &UsageExport{ExportState: StateON},
			},
		}
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{
				{
					Event:    EventView,
					OCGs:     []*Group{gBoth},
					Category: []Category{CategoryView},
				},
				{
					Event:    EventView,
					OCGs:     []*Group{gBoth},
					Category: []Category{CategoryExport},
				},
			},
		}
		state := c.DefaultState([]*Group{gBoth}, nil).Effective(nil)
		// both say ON → AND → ON
		if !state.IsOn(gBoth) {
			t.Error("expected group to be ON (AND of ON and ON)")
		}
	})
}

func TestVEIntentNotVisible(t *testing.T) {
	// A Design group under a View config should not participate.
	// VE = Not(Design group) should have no opinion, so content is visible.
	designGroup := &Group{Name: pdf.Text("DesignLayer"), Intent: []pdf.Name{"Design"}}
	allGroups := []*Group{designGroup}

	c := &Configuration{Intent: []pdf.Name{"View"}}
	state := c.DefaultState(allGroups, nil).Effective(nil)

	m := &Membership{
		VE: &VisibilityExpressionNot{
			Arg: &VisibilityExpressionGroup{Group: designGroup},
		},
	}

	if !m.IsVisible(state) {
		t.Error("expected Not(non-participating Design group) to be visible")
	}
}

func TestDefaultStateBaseStateUnchanged(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}
	allGroups := []*Group{g1, g2}

	t.Run("unchanged_groups_participate", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateUnchanged,
			OFF:       []*Group{g1},
		}
		state := c.DefaultState(allGroups, nil)
		// g1 explicitly OFF
		if state.IsOn(g1) {
			t.Error("expected g1 to be OFF")
		}
		// g2 should participate and be ON (Unchanged treats all as ON)
		if !state.Participates(g2) {
			t.Error("expected g2 to participate")
		}
		if !state.IsOn(g2) {
			t.Error("expected g2 to be ON")
		}
	})
}

func TestManualOverride(t *testing.T) {
	g := &Group{Name: pdf.Text("Manual")}
	state := &ViewState{base: map[*Group]bool{g: true}}

	if state.IsManual(g) {
		t.Error("expected group to not be manual initially")
	}

	state.SetManualState(g, false)
	if !state.IsManual(g) {
		t.Error("expected group to be manual after SetManualState")
	}
	if state.IsOn(g) {
		t.Error("expected group to be OFF after SetManualState(false)")
	}

	// clone preserves the pin
	c := state.Clone()
	if !c.IsManual(g) {
		t.Error("expected clone to preserve the pin")
	}
	if c.IsOn(g) {
		t.Error("expected clone to preserve the pinned state")
	}
}

func TestEffectiveZoom(t *testing.T) {
	t.Run("on_when_in_range", func(t *testing.T) {
		g := &Group{
			Name:  pdf.Text("ZoomLayer"),
			Usage: &Usage{Zoom: &UsageZoom{Min: 1.0, Max: 4.0}},
		}
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryZoom},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		derived := state.Effective(&ViewerContext{Zoom: 2.0})
		if !derived.IsOn(g) {
			t.Error("expected group ON at zoom 2.0 (range [1.0, 4.0))")
		}
	})

	t.Run("off_below_min", func(t *testing.T) {
		g := &Group{
			Name:  pdf.Text("ZoomLayer"),
			Usage: &Usage{Zoom: &UsageZoom{Min: 2.0, Max: 4.0}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryZoom},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		derived := state.Effective(&ViewerContext{Zoom: 1.5})
		if derived.IsOn(g) {
			t.Error("expected group OFF at zoom 1.5 (range [2.0, 4.0))")
		}
	})

	t.Run("off_at_max_strict_less_than", func(t *testing.T) {
		g := &Group{
			Name:  pdf.Text("ZoomLayer"),
			Usage: &Usage{Zoom: &UsageZoom{Min: 1.0, Max: 2.0}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryZoom},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		derived := state.Effective(&ViewerContext{Zoom: 2.0})
		if derived.IsOn(g) {
			t.Error("expected group OFF at zoom exactly 2.0 (strict < max)")
		}
	})

	t.Run("skip_when_zoom_zero", func(t *testing.T) {
		g := &Group{
			Name:  pdf.Text("ZoomLayer"),
			Usage: &Usage{Zoom: &UsageZoom{Min: 1.0, Max: 4.0}},
		}
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryZoom},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		derived := state.Effective(&ViewerContext{Zoom: 0})
		if derived.IsOn(g) {
			t.Error("expected group to remain OFF when zoom=0 (skip)")
		}
	})
}

func TestEffectiveLanguage(t *testing.T) {
	t.Run("exact_match", func(t *testing.T) {
		en := &Group{
			Name:  pdf.Text("English"),
			Usage: &Usage{Language: &UsageLanguage{Lang: language.English}},
		}
		de := &Group{
			Name:  pdf.Text("German"),
			Usage: &Usage{Language: &UsageLanguage{Lang: language.German}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{en, de},
				Category: []Category{CategoryLanguage},
			}},
		}
		state := c.DefaultState([]*Group{en, de}, nil)
		derived := state.Effective(&ViewerContext{Lang: language.English})
		if !derived.IsOn(en) {
			t.Error("expected English group ON with English locale")
		}
		if derived.IsOn(de) {
			t.Error("expected German group OFF with English locale")
		}
	})

	t.Run("partial_match_preferred", func(t *testing.T) {
		enGB := &Group{
			Name: pdf.Text("en-GB"),
			Usage: &Usage{Language: &UsageLanguage{
				Lang:      language.MustParse("en-GB"),
				Preferred: true,
			}},
		}
		enUS := &Group{
			Name: pdf.Text("en-US"),
			Usage: &Usage{Language: &UsageLanguage{
				Lang: language.MustParse("en-US"),
			}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{enGB, enUS},
				Category: []Category{CategoryLanguage},
			}},
		}
		// system locale is en-AU — no exact match, partial match on both
		state := c.DefaultState([]*Group{enGB, enUS}, nil)
		derived := state.Effective(&ViewerContext{Lang: language.MustParse("en-AU")})
		if !derived.IsOn(enGB) {
			t.Error("expected en-GB ON (partial match + Preferred)")
		}
		if derived.IsOn(enUS) {
			t.Error("expected en-US OFF (partial match, not Preferred)")
		}
	})

	t.Run("no_match", func(t *testing.T) {
		en := &Group{
			Name: pdf.Text("English"),
			Usage: &Usage{Language: &UsageLanguage{
				Lang:      language.English,
				Preferred: true,
			}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{en},
				Category: []Category{CategoryLanguage},
			}},
		}
		state := c.DefaultState([]*Group{en}, nil)
		derived := state.Effective(&ViewerContext{Lang: language.Japanese})
		if derived.IsOn(en) {
			t.Error("expected English group OFF with Japanese locale")
		}
	})

	t.Run("unknown_language", func(t *testing.T) {
		unknown := &Group{
			Name: pdf.Text("Unknown"),
			Usage: &Usage{Language: &UsageLanguage{
				Lang:      language.Und,
				Preferred: true,
			}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{unknown},
				Category: []Category{CategoryLanguage},
			}},
		}
		state := c.DefaultState([]*Group{unknown}, nil)
		derived := state.Effective(&ViewerContext{Lang: language.English})
		if derived.IsOn(unknown) {
			t.Error("expected unknown-language group OFF with English locale")
		}
	})

	t.Run("skip_when_und", func(t *testing.T) {
		en := &Group{
			Name:  pdf.Text("English"),
			Usage: &Usage{Language: &UsageLanguage{Lang: language.English}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{en},
				Category: []Category{CategoryLanguage},
			}},
		}
		state := c.DefaultState([]*Group{en}, nil)
		derived := state.Effective(&ViewerContext{Lang: language.Und})
		if !derived.IsOn(en) {
			t.Error("expected group to remain ON when lang=Und (skip)")
		}
	})
}

func TestEffectiveUser(t *testing.T) {
	t.Run("name_match", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("ForAlice"),
			Usage: &Usage{User: &UsageUser{
				Type: UserTypeIndividual,
				Name: []pdf.TextString{pdf.Text("Alice"), pdf.Text("Bob")},
			}},
		}
		c := &Configuration{
			BaseState: BaseStateOFF,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryUser},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		derived := state.Effective(&ViewerContext{UserName: "Alice"})
		if !derived.IsOn(g) {
			t.Error("expected group ON for user Alice")
		}
	})

	t.Run("name_mismatch", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("ForAlice"),
			Usage: &Usage{User: &UsageUser{
				Type: UserTypeIndividual,
				Name: []pdf.TextString{pdf.Text("Alice")},
			}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryUser},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		derived := state.Effective(&ViewerContext{UserName: "Charlie"})
		if derived.IsOn(g) {
			t.Error("expected group OFF for user Charlie")
		}
	})

	t.Run("type_filter", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("OrgLayer"),
			Usage: &Usage{User: &UsageUser{
				Type: UserTypeOrganisation,
				Name: []pdf.TextString{pdf.Text("Acme")},
			}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryUser},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		// user type is Individual, doesn't match Organisation
		derived := state.Effective(&ViewerContext{
			UserName: "Acme",
			UserType: UserTypeIndividual,
		})
		if derived.IsOn(g) {
			t.Error("expected group OFF when user type doesn't match")
		}
	})

	t.Run("skip_when_empty", func(t *testing.T) {
		g := &Group{
			Name: pdf.Text("ForAlice"),
			Usage: &Usage{User: &UsageUser{
				Type: UserTypeIndividual,
				Name: []pdf.TextString{pdf.Text("Alice")},
			}},
		}
		c := &Configuration{
			BaseState: BaseStateON,
			AS: []*UsageApplication{{
				Event:    EventView,
				OCGs:     []*Group{g},
				Category: []Category{CategoryUser},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		derived := state.Effective(&ViewerContext{UserName: ""})
		if !derived.IsOn(g) {
			t.Error("expected group to remain ON when userName empty (skip)")
		}
	})
}

func TestEffectiveANDSemantics(t *testing.T) {
	// zoom ON + language OFF = OFF
	g := &Group{
		Name: pdf.Text("Combo"),
		Usage: &Usage{
			Zoom:     &UsageZoom{Min: 1.0, Max: 4.0},
			Language: &UsageLanguage{Lang: language.German},
		},
	}
	c := &Configuration{
		BaseState: BaseStateON,
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{g},
			Category: []Category{CategoryZoom, CategoryLanguage},
		}},
	}
	state := c.DefaultState([]*Group{g}, nil)
	derived := state.Effective(&ViewerContext{
		Zoom: 2.0,              // in range → ON
		Lang: language.English, // no match → OFF
	})
	if derived.IsOn(g) {
		t.Error("expected group OFF (zoom ON AND language OFF)")
	}
}

func TestEffectiveManualOverride(t *testing.T) {
	g := &Group{
		Name:  pdf.Text("ManualLayer"),
		Usage: &Usage{Zoom: &UsageZoom{Min: 1.0, Max: 4.0}},
	}
	c := &Configuration{
		BaseState: BaseStateON,
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{g},
			Category: []Category{CategoryZoom},
		}},
	}
	state := c.DefaultState([]*Group{g}, nil)
	state.SetManualState(g, true) // user manually set to ON

	// zoom says OFF, but manual override should prevent change
	derived := state.Effective(&ViewerContext{Zoom: 0.5})
	if !derived.IsOn(g) {
		t.Error("expected manually overridden group to remain ON")
	}
}

func TestEffectiveNilContext(t *testing.T) {
	g := &Group{
		Name:  pdf.Text("Layer"),
		Usage: &Usage{Zoom: &UsageZoom{Min: 1.0, Max: 4.0}},
	}
	c := &Configuration{
		BaseState: BaseStateOFF,
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{g},
			Category: []Category{CategoryZoom},
		}},
	}
	state := c.DefaultState([]*Group{g}, nil)
	// a nil context leaves the zoom category without a magnification to read
	derived := state.Effective(nil)
	if derived.IsOn(g) {
		t.Error("expected group to remain OFF with nil context")
	}
}

func TestEffectiveNoAS(t *testing.T) {
	g := &Group{
		Name:  pdf.Text("Layer"),
		Usage: &Usage{Zoom: &UsageZoom{Min: 1.0, Max: 4.0}},
	}
	c := &Configuration{BaseState: BaseStateON}
	state := c.DefaultState([]*Group{g}, nil)
	derived := state.Effective(&ViewerContext{Zoom: 0.5})
	if !derived.IsOn(g) {
		t.Error("expected group to remain ON with no AS dicts")
	}
}

// The zero value of GroupStates is a usable, modifiable, empty snapshot.
func TestGroupStatesZeroValue(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}

	var s GroupStates
	if s.Participates(g1) {
		t.Error("expected no group to participate in the zero value")
	}
	if !s.IsOn(g1) {
		t.Error("expected a non-participating group to be visible")
	}

	s.SetState(g1, false)
	if !s.Participates(g1) || s.IsOn(g1) {
		t.Error("SetState had no effect on the zero value")
	}

	if c := s.Clone(); !c.Participates(g1) || c.IsOn(g1) {
		t.Error("clone of a lazily built snapshot lost entries")
	}
}

func TestGroupStatesEqual(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}

	snap := func(states map[*Group]bool) *GroupStates {
		s := &GroupStates{}
		for g, on := range states {
			s.SetState(g, on)
		}
		return s
	}

	cases := []struct {
		name string
		a, b *GroupStates
		want bool
	}{
		{"nil and empty", nil, &GroupStates{}, true},
		{"same", snap(map[*Group]bool{g1: true, g2: false}), snap(map[*Group]bool{g2: false, g1: true}), true},
		{"state differs", snap(map[*Group]bool{g1: true}), snap(map[*Group]bool{g1: false}), false},
		{"group differs", snap(map[*Group]bool{g1: false}), snap(map[*Group]bool{g2: false}), false},
		{"participation differs", snap(map[*Group]bool{g1: true}), &GroupStates{}, false},
		{"nil and non-empty", nil, snap(map[*Group]bool{g1: false}), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.a.Equal(c.b); got != c.want {
				t.Errorf("a.Equal(b) = %t, want %t", got, c.want)
			}
			if got := c.b.Equal(c.a); got != c.want {
				t.Errorf("b.Equal(a) = %t, want %t", got, c.want)
			}
		})
	}
}

// The zero value of ViewState is a usable, modifiable, empty state without a
// configuration.
func TestViewStateZeroValue(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}

	var s ViewState
	if s.Participates(g1) {
		t.Error("expected no group to participate in the zero value")
	}
	if !s.IsOn(g1) {
		t.Error("expected a non-participating group to be visible")
	}

	s.SetManualState(g2, false)
	if !s.Participates(g2) || s.IsOn(g2) || !s.IsManual(g2) {
		t.Error("SetManualState had no effect on the zero value")
	}

	if c := s.Clone(); !c.IsManual(g2) || c.IsOn(g2) {
		t.Error("clone of a lazily built state lost the pin")
	}

	derived := s.Effective(nil)
	if !derived.Participates(g2) || derived.IsOn(g2) {
		t.Error("derivation from the zero value lost the pin")
	}
}

// A nil *ViewState derives a nil snapshot instead of panicking, and a nil
// snapshot answers like an empty one.
func TestEffectiveNilState(t *testing.T) {
	g := &Group{Name: pdf.Text("Layer")}

	var s *ViewState
	if snap := s.Effective(&ViewerContext{Zoom: 0.5}); snap != nil {
		t.Error("expected a nil snapshot from a nil state")
	}
	if snap := s.EffectiveForPrint(nil); snap != nil {
		t.Error("expected a nil print snapshot from a nil state")
	}
	if s.Participates(g) || s.IsManual(g) || !s.IsOn(g) || s.Clone() != nil {
		t.Error("nil state answered unlike an empty one")
	}

	var snap *GroupStates
	if snap.Participates(g) || !snap.IsOn(g) || snap.Clone() != nil {
		t.Error("nil snapshot answered unlike an empty one")
	}
}

// DefaultState drops groups whose intent does not match the configuration;
// a usage application must not put them back.
func TestEffectiveIntentMismatch(t *testing.T) {
	g := &Group{
		Name:   pdf.Text("Design Layer"),
		Intent: []pdf.Name{"Design"},
		Usage:  &Usage{Zoom: &UsageZoom{Min: 1.0, Max: 4.0}},
	}
	c := &Configuration{
		BaseState: BaseStateON,
		Intent:    []pdf.Name{"View"},
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{g},
			Category: []Category{CategoryZoom},
		}},
	}
	state := c.DefaultState([]*Group{g}, nil)
	if state.Participates(g) {
		t.Fatal("expected the intent mismatch to exclude the group")
	}

	derived := state.Effective(&ViewerContext{Zoom: 0.5})
	if derived.Participates(g) {
		t.Error("expected the excluded group to stay out of the state")
	}
	if !derived.IsOn(g) {
		t.Error("expected the excluded group to stay visible")
	}
}

// The same, for the collective language evaluation: an excluded group must
// not take part in choosing the best language match either.
func TestEffectiveIntentMismatchLanguage(t *testing.T) {
	excluded := &Group{
		Name:   pdf.Text("English (design only)"),
		Intent: []pdf.Name{"Design"},
		Usage:  &Usage{Language: &UsageLanguage{Lang: language.English}},
	}
	included := &Group{
		Name:  pdf.Text("German"),
		Usage: &Usage{Language: &UsageLanguage{Lang: language.German}},
	}
	c := &Configuration{
		BaseState: BaseStateON,
		Intent:    []pdf.Name{"View"},
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{excluded, included},
			Category: []Category{CategoryLanguage},
		}},
	}
	state := c.DefaultState([]*Group{excluded, included}, nil)
	derived := state.Effective(&ViewerContext{Lang: language.German})

	if derived.Participates(excluded) {
		t.Error("expected the excluded group to stay out of the state")
	}
	if !derived.IsOn(included) {
		t.Error("expected the German group ON for a German system language")
	}
}

// A manual override fixes a group's state but does not take it out of the
// collective language evaluation: it still counts as an exact match, so the
// other groups are switched OFF rather than treated as the best match.
func TestEffectiveManualLanguageCandidate(t *testing.T) {
	manual := &Group{
		Name:  pdf.Text("American English"),
		Usage: &Usage{Language: &UsageLanguage{Lang: language.AmericanEnglish}},
	}
	other := &Group{
		Name:  pdf.Text("British English"),
		Usage: &Usage{Language: &UsageLanguage{Lang: language.BritishEnglish, Preferred: true}},
	}
	c := &Configuration{
		BaseState: BaseStateON,
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{manual, other},
			Category: []Category{CategoryLanguage},
		}},
	}
	state := c.DefaultState([]*Group{manual, other}, nil)
	state.SetManualState(manual, false)

	derived := state.Effective(&ViewerContext{Lang: language.AmericanEnglish})

	if derived.IsOn(manual) {
		t.Error("expected the manual override to be preserved")
	}
	if derived.IsOn(other) {
		t.Error("expected the British group OFF: en-US is an exact match")
	}
}

// TestDefaultStateRBGroups checks that a configuration's radio-button
// collections end up with at most one visible member, whichever way the
// configuration switches several of them on.
func TestDefaultStateRBGroups(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}
	g3 := &Group{Name: pdf.Text("Group 3")}
	allGroups := []*Group{g1, g2, g3}

	t.Run("first_visible_member_wins", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateON,
			RBGroups:  [][]*Group{{g2, g1}},
		}
		state := c.DefaultState(allGroups, nil)
		if !state.IsOn(g2) {
			t.Error("expected g2 to stay ON")
		}
		if state.IsOn(g1) {
			t.Error("expected g1 to be switched OFF")
		}
		if !state.IsOn(g3) {
			t.Error("expected g3, outside the collection, to stay ON")
		}
	})

	t.Run("on_override_decides", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateOFF,
			ON:        []*Group{g3},
			RBGroups:  [][]*Group{{g1, g2, g3}},
		}
		state := c.DefaultState(allGroups, nil)
		if !state.IsOn(g3) {
			t.Error("expected the only ON member to stay ON")
		}
	})

	t.Run("no_visible_member_left_alone", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateOFF,
			RBGroups:  [][]*Group{{g1, g2}},
		}
		state := c.DefaultState(allGroups, nil)
		for _, g := range []*Group{g1, g2} {
			if state.IsOn(g) {
				t.Errorf("expected %s to stay OFF", g.Name)
			}
		}
	})

	t.Run("duplicated_member_is_not_its_own_sibling", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateON,
			RBGroups:  [][]*Group{{g1, g1}},
		}
		state := c.DefaultState(allGroups, nil)
		if !state.IsOn(g1) {
			t.Error("expected g1 to stay ON")
		}
	})

	t.Run("non_participating_member_takes_no_part", func(t *testing.T) {
		// g1 is excluded from the state by its intent, so it must not be
		// the member which switches g2 off
		g1.Intent = []pdf.Name{"Design"}
		defer func() { g1.Intent = nil }()

		c := &Configuration{
			BaseState: BaseStateON,
			RBGroups:  [][]*Group{{g1, g2}},
		}
		state := c.DefaultState(allGroups, nil)
		if state.Participates(g1) {
			t.Fatal("expected g1 to be excluded by intent")
		}
		if !state.IsOn(g2) {
			t.Error("expected g2 to stay ON")
		}
	})
}

func TestSwitch(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}
	g3 := &Group{Name: pdf.Text("Group 3")}
	allGroups := []*Group{g1, g2, g3}

	t.Run("named_group_wins", func(t *testing.T) {
		// the opposite of the reduction in DefaultState, where the first
		// visible member wins: here the group switched on is the point
		c := &Configuration{BaseState: BaseStateON, RBGroups: [][]*Group{{g1, g2}}}
		state := c.DefaultState(allGroups, nil)
		state.Switch(g2, true)
		if !state.IsOn(g2) {
			t.Error("expected g2 to be ON")
		}
		if state.IsOn(g1) {
			t.Error("expected g1 to be switched OFF")
		}
		if !state.IsOn(g3) {
			t.Error("expected g3, outside the collection, to stay ON")
		}
	})

	t.Run("switching_off_leaves_siblings_alone", func(t *testing.T) {
		c := &Configuration{BaseState: BaseStateOFF, RBGroups: [][]*Group{{g1, g2}}}
		state := c.DefaultState(allGroups, nil)
		state.Switch(g1, false)
		if state.IsOn(g2) {
			t.Error("expected g2 to stay OFF")
		}
		if state.IsOn(g1) {
			t.Error("expected g1 to be OFF")
		}
	})

	t.Run("all_collections_of_the_group", func(t *testing.T) {
		c := &Configuration{
			BaseState: BaseStateON,
			RBGroups:  [][]*Group{{g1, g2}, {g1, g3}},
		}
		state := c.DefaultState(allGroups, nil)
		state.Switch(g1, true)
		for _, g := range []*Group{g2, g3} {
			if state.IsOn(g) {
				t.Errorf("expected %s to be switched OFF", g.Name)
			}
		}
	})

	t.Run("sibling_outside_the_state_stays_outside", func(t *testing.T) {
		g1.Intent = []pdf.Name{"Design"}
		defer func() { g1.Intent = nil }()

		c := &Configuration{BaseState: BaseStateON, RBGroups: [][]*Group{{g1, g2}}}
		state := c.DefaultState(allGroups, nil)
		state.Switch(g2, true)
		if state.Participates(g1) {
			t.Error("expected g1 to stay out of the state")
		}
	})

	t.Run("switched_groups_are_manual", func(t *testing.T) {
		c := &Configuration{BaseState: BaseStateON, RBGroups: [][]*Group{{g1, g2}}}
		state := c.DefaultState(allGroups, nil)
		state.Switch(g1, true)
		for _, g := range []*Group{g1, g2} {
			if !state.IsManual(g) {
				t.Errorf("expected %s to be marked as set manually", g.Name)
			}
		}
	})

	t.Run("state_without_configuration", func(t *testing.T) {
		state := &ViewState{base: map[*Group]bool{g1: true, g2: true}}
		state.Switch(g2, true)
		if !state.IsOn(g1) {
			t.Error("expected g1 to be left alone")
		}
		if !state.IsManual(g2) {
			t.Error("expected g2 to be marked as set manually")
		}
	})

	t.Run("clone_keeps_the_relationships", func(t *testing.T) {
		c := &Configuration{BaseState: BaseStateON, RBGroups: [][]*Group{{g1, g2}}}
		state := c.DefaultState(allGroups, nil).Clone()
		state.Switch(g2, true)
		if state.IsOn(g1) {
			t.Error("expected g1 to be switched OFF in the clone")
		}
	})
}

// Usage recommendations must not break the radio-button invariant: with
// several members of one collection recommended on, the derivation keeps at
// most one visible (8.11.4.3).
func TestEffectiveRBGroups(t *testing.T) {
	g1 := &Group{
		Name:  pdf.Text("Overview"),
		Usage: &Usage{Zoom: &UsageZoom{Min: 0, Max: 4}},
	}
	g2 := &Group{
		Name:  pdf.Text("Detail"),
		Usage: &Usage{Zoom: &UsageZoom{Min: 2, Max: 100}},
	}
	c := &Configuration{
		OFF:      []*Group{g1, g2},
		RBGroups: [][]*Group{{g1, g2}},
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{g1, g2},
			Category: []Category{CategoryZoom},
		}},
	}
	state := c.DefaultState([]*Group{g1, g2}, nil)

	// zoom 3 recommends both on; the first member in array order survives
	derived := state.Effective(&ViewerContext{Zoom: 3})
	if !derived.IsOn(g1) || derived.IsOn(g2) {
		t.Errorf("got g1=%v g2=%v at zoom 3, want the first member alone",
			derived.IsOn(g1), derived.IsOn(g2))
	}

	// outside the overlap the recommendations agree with the invariant
	derived = state.Effective(&ViewerContext{Zoom: 10})
	if derived.IsOn(g1) || !derived.IsOn(g2) {
		t.Errorf("got g1=%v g2=%v at zoom 10, want the second member alone",
			derived.IsOn(g1), derived.IsOn(g2))
	}
}

// A pinned member that is on wins its radio-button collections, whatever the
// array order says.
func TestEffectiveRBGroupsPinnedWins(t *testing.T) {
	g1 := &Group{
		Name:  pdf.Text("Overview"),
		Usage: &Usage{Zoom: &UsageZoom{Min: 0, Max: 4}},
	}
	g2 := &Group{Name: pdf.Text("Detail")}
	c := &Configuration{
		RBGroups: [][]*Group{{g1, g2}},
		AS: []*UsageApplication{{
			Event:    EventView,
			OCGs:     []*Group{g1},
			Category: []Category{CategoryZoom},
		}},
	}
	state := c.DefaultState([]*Group{g1, g2}, nil)
	// pin without radio-button handling, so the reduction alone must
	// resolve the collection
	state.SetManualState(g2, true)

	// zoom 1 recommends g1 on, but the pinned g2 wins the collection
	derived := state.Effective(&ViewerContext{Zoom: 1})
	if derived.IsOn(g1) || !derived.IsOn(g2) {
		t.Errorf("got g1=%v g2=%v, want the pinned member alone",
			derived.IsOn(g1), derived.IsOn(g2))
	}
}

// A member on from the prescribed states alone stands beside a pinned
// member: the only way to reach that combination is a set-OCG-state action
// that asked for radio-button relationships to be ignored, and the reduction
// must not take back what the action asked for.
func TestEffectiveRBGroupsIgnoreRBPair(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}
	c := &Configuration{
		OFF:      []*Group{g2},
		RBGroups: [][]*Group{{g1, g2}},
	}
	state := c.DefaultState([]*Group{g1, g2}, nil)
	state.SetManualState(g2, true) // ignore-RB action: g1 stays on from base

	derived := state.Effective(nil)
	if !derived.IsOn(g1) || !derived.IsOn(g2) {
		t.Errorf("got g1=%v g2=%v, want both on",
			derived.IsOn(g1), derived.IsOn(g2))
	}
}

// Several pinned members switched on at once — a set-OCG-state action that
// asks for radio-button relationships to be ignored — survive the reduction:
// the reduction never rewrites a pin.
func TestEffectiveRBGroupsPinnedPair(t *testing.T) {
	g1 := &Group{Name: pdf.Text("Group 1")}
	g2 := &Group{Name: pdf.Text("Group 2")}
	g3 := &Group{Name: pdf.Text("Group 3")}
	c := &Configuration{
		OFF:      []*Group{g2, g3},
		RBGroups: [][]*Group{{g1, g2, g3}},
	}
	state := c.DefaultState([]*Group{g1, g2, g3}, nil)
	state.SetManualState(g1, true)
	state.SetManualState(g2, true)

	derived := state.Effective(nil)
	if !derived.IsOn(g1) || !derived.IsOn(g2) {
		t.Errorf("got g1=%v g2=%v, want both pins kept",
			derived.IsOn(g1), derived.IsOn(g2))
	}
	if derived.IsOn(g3) {
		t.Error("expected the unpinned member to be off")
	}
}

// A derived snapshot is independent of the state it came from.
func TestEffectiveIsASnapshot(t *testing.T) {
	g := &Group{Name: pdf.Text("Layer")}
	c := &Configuration{}
	state := c.DefaultState([]*Group{g}, nil)

	derived := state.Effective(nil)
	state.Switch(g, false)
	if !derived.IsOn(g) {
		t.Error("expected the snapshot to keep the state at derivation time")
	}
}

func TestEffectiveForPrint(t *testing.T) {
	t.Run("print_state_applied", func(t *testing.T) {
		g := &Group{
			Name:  pdf.Text("Watermark"),
			Usage: &Usage{Print: &UsagePrint{PrintState: StateON}},
		}
		c := &Configuration{
			OFF: []*Group{g},
			AS: []*UsageApplication{{
				Event:    EventPrint,
				OCGs:     []*Group{g},
				Category: []Category{CategoryPrint},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)

		if state.Effective(nil).IsOn(g) {
			t.Error("expected the group to be off on screen")
		}
		if !state.EffectiveForPrint(nil).IsOn(g) {
			t.Error("expected the group to be on in print")
		}
	})

	t.Run("print_overrides_pins", func(t *testing.T) {
		g := &Group{
			Name:  pdf.Text("Watermark"),
			Usage: &Usage{Print: &UsagePrint{PrintState: StateON}},
		}
		c := &Configuration{
			AS: []*UsageApplication{{
				Event:    EventPrint,
				OCGs:     []*Group{g},
				Category: []Category{CategoryPrint},
			}},
		}
		state := c.DefaultState([]*Group{g}, nil)
		state.Switch(g, false)

		if !state.EffectiveForPrint(nil).IsOn(g) {
			t.Error("expected the print recommendation to override the pin")
		}
		if state.Effective(nil).IsOn(g) {
			t.Error("expected the pin to remain in force for the view")
		}
	})

	t.Run("print_recommendation_wins_collections", func(t *testing.T) {
		g1 := &Group{Name: pdf.Text("Screen variant")}
		g2 := &Group{
			Name:  pdf.Text("Print variant"),
			Usage: &Usage{Print: &UsagePrint{PrintState: StateON}},
		}
		c := &Configuration{
			OFF:      []*Group{g2},
			RBGroups: [][]*Group{{g1, g2}},
			AS: []*UsageApplication{{
				Event:    EventPrint,
				OCGs:     []*Group{g2},
				Category: []Category{CategoryPrint},
			}},
		}
		state := c.DefaultState([]*Group{g1, g2}, nil)

		derived := state.EffectiveForPrint(nil)
		if derived.IsOn(g1) || !derived.IsOn(g2) {
			t.Errorf("got g1=%v g2=%v, want the print recommendation alone",
				derived.IsOn(g1), derived.IsOn(g2))
		}
	})

	t.Run("no_print_dicts", func(t *testing.T) {
		g := &Group{Name: pdf.Text("Layer")}
		c := &Configuration{}
		state := c.DefaultState([]*Group{g}, nil)
		state.Switch(g, false)

		if state.EffectiveForPrint(nil).IsOn(g) {
			t.Error("expected the view state to carry through unchanged")
		}
	})
}
