package protocol

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestAUDPZeroFixed32WireValues(t *testing.T) {
	for _, tt := range []struct {
		name    string
		message proto.Message
		tag     byte
	}{
		{"first-flight packet number", &AudpLongHeader{}, 0x25},
		{"symbol excluded from XOR", &AudpData{}, 0x0d},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// An explicit fixed32 zero and an omitted field encode the same value.
			require.NoError(t, proto.Unmarshal([]byte{tt.tag, 0, 0, 0, 0}, tt.message))
			data, err := proto.Marshal(tt.message)
			require.NoError(t, err)
			require.Empty(t, data)

			nonzero := []byte{tt.tag, 1, 2, 3, 4}
			require.NoError(t, proto.Unmarshal(nonzero, tt.message))
			data, err = proto.Marshal(tt.message)
			require.NoError(t, err)
			require.Equal(t, nonzero, data)
		})
	}
}
