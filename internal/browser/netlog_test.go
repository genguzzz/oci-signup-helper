package browser

import (
	"strings"
	"testing"
)

func TestMaskNetLogHidesSecretsAndCardLikeDigits(t *testing.T) {
	in := `{"value":"S3cret!pw","card":"4111 1111 1111 1111","cvv":"737","n":"5555555555554444","ts":1765166400123,"ts2":1796702394110}`
	out := maskNetLog(in, []string{"S3cret!pw", "737"})
	for _, leak := range []string{"S3cret!pw", "4111 1111", "5555555555554444", `"737"`} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, "1765166400123") || !strings.Contains(out, "1796702394110") {
		t.Fatalf("short numbers must stay readable: %s", out)
	}
}
