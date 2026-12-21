package main

import "testing"

func TestEarlyDispatch(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--link-console", "state", "keys", "profile"}, "link-console"},
		{[]string{"--link-admin", "state", "profile"}, "link-admin"},
		{[]string{"--link-only"}, ""},
		{[]string{"--unpatch"}, ""},
		{[]string{"-f"}, ""},
	} {
		if got := earlyMode(tc.args); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
