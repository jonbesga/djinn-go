package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Iterations is the PBKDF2 work factor for new passwords. Weaker existing
// hashes are upgraded when their owner logs in.
var Iterations = 1_200_000

const algorithm = "pbkdf2_sha256"

// HashPassword hashes a password in the same format as Django, so accounts
// can be moved between the two.
func HashPassword(password string) string { return hashWith(password, rand.Text(), Iterations) }

func hashWith(password, salt string, iterations int) string {
	key, err := pbkdf2.Key(sha256.New, password, []byte(salt), iterations, sha256.Size)
	if err != nil {
		panic(err) // only for invalid parameters
	}
	return fmt.Sprintf("%s$%d$%s$%s", algorithm, iterations, salt, base64.StdEncoding.EncodeToString(key))
}

// CheckHash reports whether password matches the hash, and whether the hash
// should be replaced with a stronger one.
func CheckHash(password, encoded string) (ok, upgrade bool) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != algorithm {
		return false, false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < 1 {
		return false, false
	}
	ok = subtle.ConstantTimeCompare([]byte(hashWith(password, parts[2], n)), []byte(encoded)) == 1
	return ok, ok && n < Iterations
}

// ValidatePassword rejects passwords that are easy to guess.
func ValidatePassword(password, username string) error {
	switch {
	case utf8.RuneCountInString(password) < 8:
		return errors.New("Use at least 8 characters for the password.")
	case len(password) > 4096:
		return errors.New("This password is too long.")
	case strings.Trim(password, "0123456789") == "":
		return errors.New("The password cannot be only digits.")
	case username != "" && strings.EqualFold(password, username):
		return errors.New("The password cannot be the same as the username.")
	case strings.Contains(" password password1 password123 qwertyui qwertyuiop iloveyou sunshine princess football baseball ", " "+strings.ToLower(password)+" "):
		return errors.New("This password is too common.")
	}
	return nil
}
