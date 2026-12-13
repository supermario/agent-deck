package web

import (
	"reflect"
	"testing"
)

func TestRemoteTranscriptArgsPutAfterBeforeTheID(t *testing.T) {
	if got := remoteTranscriptArgs("abc", ""); !reflect.DeepEqual(got, []string{"mobile-transcript", "abc"}) {
		t.Fatalf("no after: %v", got)
	}
	if got := remoteTranscriptArgs("abc", "362"); !reflect.DeepEqual(got, []string{"mobile-transcript", "--after", "362", "abc"}) {
		t.Fatalf("after: %v", got)
	}
}
