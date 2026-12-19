package content

import "testing"

func TestSchemaOptionLabelTranslations(t *testing.T) {
	raw := []byte(`
name: doctor
label: Doctor
folder: content/doctors
fields:
  - name: availability
    label: Status
    type: radio
    options:
      - label: Accepting New Patients
        labels:
          nl: Nieuwe patiënten welkom
          fr: Nouveaux patients acceptés
          en: Accepting New Patients
        value: accepting
      - label: Waitlist Only
        value: waitlist
`)

	sc, err := ParseSchema(raw)
	if err != nil {
		t.Fatalf("ParseSchema failed: %v", err)
	}

	if got := sc.OptionLabel("availability", "accepting", "nl"); got != "Nieuwe patiënten welkom" {
		t.Fatalf("nl label = %q, want %q", got, "Nieuwe patiënten welkom")
	}
	if got := sc.OptionLabel("availability", "accepting", "fr"); got != "Nouveaux patients acceptés" {
		t.Fatalf("fr label = %q, want %q", got, "Nouveaux patients acceptés")
	}
	// Missing language falls back to default label
	if got := sc.OptionLabel("availability", "accepting", "de"); got != "Accepting New Patients" {
		t.Fatalf("de fallback label = %q, want %q", got, "Accepting New Patients")
	}
	// Option without labels map falls back to label
	if got := sc.OptionLabel("availability", "waitlist", "nl"); got != "Waitlist Only" {
		t.Fatalf("waitlist fallback label = %q, want %q", got, "Waitlist Only")
	}
	// Unknown option falls back to raw value
	if got := sc.OptionLabel("availability", "closed", "nl"); got != "closed" {
		t.Fatalf("unknown value fallback = %q, want %q", got, "closed")
	}
}
