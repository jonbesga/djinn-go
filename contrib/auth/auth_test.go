package auth

import "testing"

func TestPasswords(t *testing.T) {
	// Produced by Django: PBKDF2PasswordHasher().encode("lètmein", "seasalt", 10000)
	const django = "pbkdf2_sha256$10000$seasalt$CWWFdHOWwPnki7HvkcqN9iA2T3KLW1cf2uZ5kvArtVY="
	if ok, upgrade := CheckHash("lètmein", django); !ok || !upgrade {
		t.Error("cannot verify a Django hash", ok, upgrade)
	}
	Iterations = 1000
	h := HashPassword("secret pass")
	if ok, upgrade := CheckHash("secret pass", h); !ok || upgrade {
		t.Error("round trip")
	}
	for _, bad := range []string{"", "x", "pbkdf2_sha256$0$a$b", "pbkdf2_sha256$x$a$b", "md5$1$a$b", h + "x"} {
		if ok, _ := CheckHash("secret pass", bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, p := range []string{"short", "1234567890", "Username1", "password123"} {
		if ValidatePassword(p, "username1") == nil {
			t.Errorf("allowed %q", p)
		}
	}
	if err := ValidatePassword("correct horse", "username1"); err != nil {
		t.Error(err)
	}
}
