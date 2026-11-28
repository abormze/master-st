package config

import "testing"

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"𝟭𝟭𝟲𝟭𝟵":     "11619",
		"𝟳𝟮𝟬𝟬 ":     "7200",
		"١١٦١٩":     "11619",
		"１１６１９":     "11619",
		"\u200e11619": "11619",
		"𝗘𝟳𝗗𝟬𝗙":     "E7D0F",
		" 11619 ":   "11619",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q)=%q want %q", in, got, want)
		}
	}
	if Num(M{"f": "𝟭𝟭𝟲𝟭𝟵"}, "f") != 11619 {
		t.Error("Num unicode")
	}
}
