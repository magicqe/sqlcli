package ai

import (
	"strings"
	"testing"

	"sqlcli/internal/db"
)

func testSchema() *connSchema {
	cs := &connSchema{cols: map[string][]db.SchemaColumn{}, desc: map[string]string{}, shared: map[int]*sharedDesc{},
		comments: map[string]string{}, fks: map[string][]string{}}
	for _, t := range []string{"ORDERS", "CUSTOMERS", "ITEMS", "AUDIT_LOG", "MRTG_LOG"} {
		cs.objects = append(cs.objects, db.SchemaObject{Type: "TABLE", Name: t, Valid: true})
		cs.cols[t] = []db.SchemaColumn{{Table: t, Name: "ID", Type: "NUMBER", NotNull: true}}
	}
	cs.objects = append(cs.objects, db.SchemaObject{Type: "PACKAGE", Name: "PKG", Valid: true})
	cs.fks["ORDERS"] = []string{"CUSTOMER_ID -> CUSTOMERS(ID)"}
	cs.fks["ITEMS"] = []string{"ORDER_ID -> ORDERS(ID)"}
	return cs
}

func TestSchemaSplit(t *testing.T) {
	s := NewSchemaCache()
	cs := testSchema()
	kinds, _ := cs.kinds()

	// everything fits: the shared part describes all tables, sorted; no extra
	all := s.split(cs, kinds, []string{"MRTG_LOG", "ORDERS"}, 30, "SQL")
	if all.Extra != "" || !strings.Contains(all.Shared, "TABLE AUDIT_LOG (ID NUMBER NOT NULL)\nTABLE CUSTOMERS") ||
		!strings.Contains(all.Shared, "Tables: AUDIT_LOG, CUSTOMERS, ITEMS, MRTG_LOG, ORDERS\n") || !strings.Contains(all.Shared, "Code: package PKG") {
		t.Fatalf("all:\n%s\nextra:\n%s", all.Shared, all.Extra)
	}
	if again := s.split(cs, kinds, []string{"ITEMS"}, 30, "SQL"); again.Shared != all.Shared {
		t.Fatal("the shared part depends on the picks")
	}

	// max 3 of 5: the 3 most connected by foreign keys, whatever the request;
	// a picked table outside them goes to the extra part
	few := s.split(cs, kinds, []string{"MRTG_LOG", "ORDERS"}, 3, "SQL")
	for _, want := range []string{"TABLE CUSTOMERS", "TABLE ITEMS", "TABLE ORDERS"} {
		if !strings.Contains(few.Shared, want) {
			t.Errorf("shared lacks %s:\n%s", want, few.Shared)
		}
	}
	if strings.Contains(few.Shared, "TABLE MRTG_LOG") || strings.Contains(few.Shared, "TABLE AUDIT_LOG") ||
		few.Extra != "TABLE MRTG_LOG (ID NUMBER NOT NULL)\n" {
		t.Fatalf("few:\n%s\nextra:\n%s", few.Shared, few.Extra)
	}
	if other := s.split(cs, kinds, []string{"AUDIT_LOG"}, 3, "SQL"); other.Shared != few.Shared || other.Extra != "TABLE AUDIT_LOG (ID NUMBER NOT NULL)\n" {
		t.Fatalf("other request: %q", other.Extra)
	}
}

func TestSchemaSkills(t *testing.T) {
	s := NewSchemaCache()
	cs := testSchema()
	cs.skills = []db.AISkill{
		{Name: "Traffic", AppliesTo: "ALL", Content: "MRTG_LOG speeds are bits per second.\r\nDATUM is the sample time."},
		{Name: "SQL style", AppliesTo: "SQL", Content: "Always order the result."},
		{Name: "Fixes", AppliesTo: "FIX", Content: "Keep comments."},
		{Name: "Empty", AppliesTo: "ALL", Content: "  "},
	}
	kinds, _ := cs.kinds()
	sqlS := s.split(cs, kinds, nil, 30, "SQL")
	fixS := s.split(cs, kinds, nil, 30, "FIX")
	inl := s.split(cs, kinds, nil, 30, "INLINE")
	// ALL skills in the shared (cached) part, the same for every kind
	if sqlS.Shared != fixS.Shared || sqlS.Shared != inl.Shared ||
		!strings.HasSuffix(sqlS.Shared, "\nNotes from the AI_SKILL table (written by the users of this schema; follow them):\n## Traffic\nMRTG_LOG speeds are bits per second.\nDATUM is the sample time.\n") ||
		strings.Contains(sqlS.Shared, "Empty") || strings.Contains(sqlS.Shared, "SQL style") {
		t.Fatalf("shared:\n%s", sqlS.Shared)
	}
	// a kind's own skills with the request
	if sqlS.Extra != "More notes from the AI_SKILL table for this kind of request:\n## SQL style\nAlways order the result.\n\n" ||
		!strings.Contains(fixS.Extra, "## Fixes") || inl.Extra != "" {
		t.Fatalf("extra: sql %q fix %q inline %q", sqlS.Extra, fixS.Extra, inl.Extra)
	}
}
