package helper

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveChannelModelForRelayAndSupplierDisplay(t *testing.T) {
	mapping := map[string]string{"self": "self", "one": "two", "two": "end", "end": "end", "loop": "back", "back": "loop"}
	for _, test := range []struct {
		input, target string
		self          bool
	}{
		{"untouched", "untouched", false}, {"self", "self", true}, {"one", "end", false},
	} {
		target, self, err := ResolveChannelModel(mapping, test.input)
		require.NoError(t, err)
		require.Equal(t, test.target, target)
		require.Equal(t, test.self, self)
	}
	_, _, err := ResolveChannelModel(mapping, "loop")
	require.Error(t, err)
}
