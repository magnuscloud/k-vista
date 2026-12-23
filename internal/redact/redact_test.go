package redact

import (
	"strings"
	"testing"
)

func TestTextHidesCredentials(t *testing.T) {
	const pw = "S3cretPw"
	for _, in := range []string{
		"cannot connect to postgres://app:S3cretPw@db:5432/x",
		"redis://:S3cretPw@cache:6379 refused",
		"amqp://u:p@S3cretPw@mq:5672",
		"dial app:S3cretPw@tcp(db:3306)/orders failed",
		"login failed password=S3cretPw user=bob",
		"DB_PASSWORD=S3cretPw",
		"Server=db;Password=S3cretPw;Database=x",
		`{"user":"bob","password":"S3cretPw","ok":false}`,
		`{\"user\":\"bob\",\"password\":\"S3cretPw\"}`,
		`password="two S3cretPw words"`,
		"password: S3cretPw",
		"password: S3cretPw rejected by server",
		"password: hunterS3cretPw, user: bob",
		"GET /cb?token=S3cretPw&state=1",
		"mysql --password S3cretPw --host db",
		"Authorization: Bearer S3cretPw.abc",
		"Authorization: Basic S3cretPw==",
		"sent bearer S3cretPwS3cretPw",
		"client_secret=S3cretPw",
		"AccountKey=S3cretPw==;EndpointSuffix=x",
		"-----BEGIN RSA PRIVATE KEY-----\nS3cretPw\n-----END RSA PRIVATE KEY-----",
		"-----BEGIN PRIVATE KEY-----\nS3cretPw",
	} {
		got := Text(in)
		if strings.Contains(got, pw) {
			t.Errorf("shown: %q -> %q", in, got)
		}
		if strings.Count(got, "\n") != strings.Count(in, "\n") {
			t.Errorf("line breaks changed: %q -> %q", in, got)
		}
		if again := Text(got); again != got {
			t.Errorf("not stable: %q -> %q", got, again)
		}
	}
	for _, tok := range []string{"AKIAABCDEFGHIJKLMNOP", "ghp_abcdefghijklmnopqrstuvwxyz0123", "eyJhbGciOi.eyJzdWIiOi.c2ln"} {
		if got := Text("used " + tok + " here"); strings.Contains(got, tok) || !strings.HasSuffix(got, " here") {
			t.Errorf("token shown: %q", got)
		}
	}
	if got := Text("postgres://app:S3cretPw@db:5432/x"); got != "postgres://app:****@db:5432/x" {
		t.Errorf("host and user must stay: %q", got)
	}
	if got := Text("password=S3cretPw user=bob"); got != "password=**** user=bob" {
		t.Errorf("the rest of the line must stay: %q", got)
	}
}

func TestTextKeepsDiagnostics(t *testing.T) {
	for _, in := range []string{
		"couldn't find key password in Secret application-dev/checkout-db",
		`password authentication failed for user "app"`,
		`secret "db-1" not found`,
		"invalid token: malformed",
		"token: unexpected end of input",
		"token: signature does not match",
		"dial tcp 10.0.0.5:5432: connect: connection refused",
		"http://api:8080/v1?email=a@b.com returned 500",
		"image registry/app@sha256:abc123 not found",
		"kubectl create secret generic db -n x --from-literal=password=<value>  # or edit the existing Secret",
		"kubectl create secret docker-registry regcred --docker-password=<token>",
	} {
		if got := Text(in); got != in {
			t.Errorf("changed: %q -> %q", in, got)
		}
	}
}
