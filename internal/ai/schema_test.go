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
	all := s.split(cs, kinds, []string{"MRTG_LOG", "ORDERS"}, 30)
	if all.Extra != "" || !strings.Contains(all.Shared, "TABLE AUDIT_LOG (ID NUMBER NOT NULL)\nTABLE CUSTOMERS") ||
		!strings.Contains(all.Shared, "Tables: AUDIT_LOG, CUSTOMERS, ITEMS, MRTG_LOG, ORDERS\n") || !strings.Contains(all.Shared, "Code: package PKG") {
		t.Fatalf("all:\n%s\nextra:\n%s", all.Shared, all.Extra)
	}
	if again := s.split(cs, kinds, []string{"ITEMS"}, 30); again.Shared != all.Shared {
		t.Fatal("the shared part depends on the picks")
	}

	// max 3 of 5: the 3 most connected by foreign keys, whatever the request;
	// a picked table outside them goes to the extra part
	few := s.split(cs, kinds, []string{"MRTG_LOG", "ORDERS"}, 3)
	for _, want := range []string{"TABLE CUSTOMERS", "TABLE ITEMS", "TABLE ORDERS"} {
		if !strings.Contains(few.Shared, want) {
			t.Errorf("shared lacks %s:\n%s", want, few.Shared)
		}
	}
	if strings.Contains(few.Shared, "TABLE MRTG_LOG") || strings.Contains(few.Shared, "TABLE AUDIT_LOG") ||
		few.Extra != "TABLE MRTG_LOG (ID NUMBER NOT NULL)\n" {
		t.Fatalf("few:\n%s\nextra:\n%s", few.Shared, few.Extra)
	}
	if other := s.split(cs, kinds, []string{"AUDIT_LOG"}, 3); other.Shared != few.Shared || other.Extra != "TABLE AUDIT_LOG (ID NUMBER NOT NULL)\n" {
		t.Fatalf("other request: %q", other.Extra)
	}
}
