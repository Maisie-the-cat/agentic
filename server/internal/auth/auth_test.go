package auth

import "testing"

func TestGenerateHashVerify(t *testing.T) {
	token, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 48 {
		t.Fatalf("token length = %d, want 48 hex chars", len(token))
	}
	other, _ := Generate()
	if token == other {
		t.Fatal("generated tokens must differ")
	}
	hash := Hash(token)
	if !Verify(token, hash) {
		t.Fatal("correct token should verify")
	}
	for _, bad := range []string{"", other, token + "x"} {
		if Verify(bad, hash) {
			t.Fatalf("token %q should not verify", bad)
		}
	}
	for _, badHash := range []string{"", "not-hex", "abcd"} {
		if Verify(token, badHash) {
			t.Fatalf("hash %q should not verify", badHash)
		}
	}
}

func TestRandomName(t *testing.T) {
	name, err := RandomName(16)
	if err != nil {
		t.Fatal(err)
	}
	if len(name) != 32 {
		t.Fatalf("RandomName(16) length = %d, want 32", len(name))
	}
}
