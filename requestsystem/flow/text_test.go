package flow

import (
	"os"
	"testing"
)

// Everything people read is in text.go.
func TestTextsNeverSayYou(t *testing.T) {
	source, err := os.ReadFile("text.go")
	if err != nil {
		t.Fatal(err)
	}
	if bad := badWords.FindAllString(string(source), -1); bad != nil {
		t.Errorf("a text speaks to the reader or of a deletion: %q", bad)
	}
}
