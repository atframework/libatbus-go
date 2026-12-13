// Copyright 2026 atframework
//
// The wire format of UnpackMessage. The head and the forward_data of a data-transform body
// are decoded without proto.Unmarshal. These tests compare what UnpackMessage makes of the
// bytes with what proto.Unmarshal makes of them, for the shapes the fast decoders take and
// for those they hand over, and check what the node's receive path may do with a content
// that refers to the buffer of its event.

package libatbus_impl

import (
	"bytes"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	buffer "github.com/atframework/libatbus-go/buffer"
	io_stream "github.com/atframework/libatbus-go/channel/io_stream"
	error_code "github.com/atframework/libatbus-go/error_code"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func unpackTestVarint(field protowire.Number, value uint64) []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, field, protowire.VarintType), value)
}

func unpackTestBytes(field protowire.Number, value []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, field, protowire.BytesType), value)
}

func unpackTestJoin(parts ...[]byte) []byte {
	var out []byte
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

// unpackTestPacked writes varints the way a packed repeated field carries them.
func unpackTestPacked(values ...uint64) []byte {
	var out []byte
	for _, value := range values {
		out = protowire.AppendVarint(out, value)
	}
	return out
}

// unpackTestForwardData writes a forward_data with a payload of n bytes.
func unpackTestForwardData(n int) []byte {
	return unpackTestJoin(
		unpackTestVarint(1, 0x1234), unpackTestVarint(2, 0x5678), unpackTestBytes(3, unpackTestPacked(1, 2, 3)),
		unpackTestBytes(4, packTestBytes(n)), unpackTestVarint(5, 1),
	)
}

// unpackTestForward wraps a forward_data with a payload of n bytes into a data_transform_req.
func unpackTestForward(n int) []byte {
	return unpackTestBytes(3, unpackTestForwardData(n))
}

// unpackTestFrame puts a head and a body into a message frame.
func unpackTestFrame(t *testing.T, head, body []byte) []byte {
	t.Helper()
	vintSize := buffer.VintEncodedSize(uint64(len(head)))
	wire := make([]byte, vintSize, vintSize+len(head)+len(body))
	require.Equal(t, vintSize, buffer.WriteVint(uint64(len(head)), wire))
	wire = append(wire, head...)
	wire = append(wire, body...)
	return wire
}

// unpackTestReference decodes with proto.Unmarshal alone, the way UnpackMessage did before
// the fast decoders, for a head without crypto or compression.
func unpackTestReference(wire []byte, maxBodySize int) (error_code.ErrorType, *protocol.MessageHead, *protocol.MessageBody) {
	if maxBodySize > 0 && uint64(len(wire)) > uint64(maxBodySize)+types.ATBUS_MACRO_MAX_FRAME_HEADER {
		return error_code.EN_ATBUS_ERR_INVALID_SIZE, nil, nil
	}
	headSize, headVintSize := buffer.ReadVint(wire)
	if headVintSize == 0 || headSize > uint64(len(wire)-headVintSize) {
		return error_code.EN_ATBUS_ERR_INVALID_SIZE, nil, nil
	}
	head := &protocol.MessageHead{}
	if err := proto.Unmarshal(wire[headVintSize:headVintSize+int(headSize)], head); err != nil {
		return error_code.EN_ATBUS_ERR_UNPACK, nil, nil
	}
	body := &protocol.MessageBody{}
	bodySize := head.GetBodySize()
	if bodySize == 0 {
		return error_code.EN_ATBUS_ERR_SUCCESS, head, body
	}
	if maxBodySize > 0 && bodySize > uint64(maxBodySize)+types.ATBUS_MACRO_MAX_FRAME_HEADER {
		return error_code.EN_ATBUS_ERR_INVALID_SIZE, head, nil
	}
	rest := wire[headVintSize+int(headSize):]
	if bodySize > uint64(len(rest)) {
		return error_code.EN_ATBUS_ERR_INVALID_SIZE, head, nil
	}
	if err := proto.Unmarshal(rest[:bodySize], body); err != nil {
		return error_code.EN_ATBUS_ERR_UNPACK, head, nil
	}
	return error_code.EN_ATBUS_ERR_SUCCESS, head, body
}

// requireUnpackTestSame checks a decoded message against the reference: the fields, the
// unknown fields (through the serialization) and whether bytes and repeated fields are set.
func requireUnpackTestSame(t *testing.T, code error_code.ErrorType, got *types.Message,
	wantCode error_code.ErrorType, wantHead *protocol.MessageHead, wantBody *protocol.MessageBody) {
	t.Helper()
	require.Equal(t, wantCode, code)
	if int32(wantCode) < 0 {
		return
	}
	require.True(t, proto.Equal(wantHead, got.GetHead()), "head differs from the Protobuf reference")
	require.True(t, proto.Equal(wantBody, got.GetBody()), "body differs from the Protobuf reference")
	// Registration messages can contain maps. Compare the same key order on both sides.
	marshal := proto.MarshalOptions{Deterministic: true}
	wantHeadBytes, err := marshal.Marshal(wantHead)
	require.NoError(t, err)
	gotHeadBytes, err := marshal.Marshal(got.GetHead())
	require.NoError(t, err)
	require.Equal(t, wantHeadBytes, gotHeadBytes)
	wantBodyBytes, err := marshal.Marshal(wantBody)
	require.NoError(t, err)
	gotBodyBytes, err := marshal.Marshal(got.GetBody())
	require.NoError(t, err)
	require.Equal(t, wantBodyBytes, gotBodyBytes)
	for _, pair := range [][2]*protocol.ForwardData{
		{wantBody.GetDataTransformReq(), got.GetBody().GetDataTransformReq()},
		{wantBody.GetDataTransformRsp(), got.GetBody().GetDataTransformRsp()},
	} {
		if pair[0] != nil {
			require.NotNil(t, pair[1])
			assert.Equal(t, pair[0].Content == nil, pair[1].Content == nil, "is the content set")
			assert.Equal(t, pair[0].Router == nil, pair[1].Router == nil, "is the router set")
		}
	}
}

// TestUnpackDataTransformMatchesProto decodes every head shape with every body shape and
// compares the result with proto.Unmarshal, with the content copied and with it aliased.
func TestUnpackDataTransformMatchesProto(t *testing.T) {
	const content = 300
	forward := unpackTestForwardData(content)
	headShapes := []struct {
		name string
		head func(bodySize uint64) []byte
	}{
		{"empty", func(bodySize uint64) []byte { return unpackTestVarint(9, bodySize) }},
		{"integers", func(bodySize uint64) []byte {
			return unpackTestJoin(unpackTestVarint(1, 6), unpackTestVarint(2, 10001), unpackTestVarint(3, 0xffffffff),
				unpackTestVarint(4, 42), unpackTestVarint(5, 0x1234), unpackTestVarint(9, bodySize))
		}},
		{"negative integers", func(bodySize uint64) []byte {
			// Only result_code is sint32. Version and type use sign-extended int32 varints.
			version, appType := int32(-3), int32(-10001)
			return unpackTestJoin(unpackTestVarint(1, uint64(version)), unpackTestVarint(2, uint64(appType)),
				unpackTestVarint(3, protowire.EncodeZigZag(-1)), unpackTestVarint(9, bodySize))
		}},
		{"positive result", func(bodySize uint64) []byte {
			return unpackTestJoin(unpackTestVarint(3, protowire.EncodeZigZag(math.MaxInt32)), unpackTestVarint(9, bodySize))
		}},
		{"wide integers", func(bodySize uint64) []byte {
			return unpackTestJoin(unpackTestVarint(1, math.MaxUint64), unpackTestVarint(2, 1<<40+5), unpackTestVarint(3, math.MaxUint64),
				unpackTestVarint(4, math.MaxUint64), unpackTestVarint(5, 1<<63), unpackTestVarint(9, bodySize))
		}},
		{"repeated field", func(bodySize uint64) []byte {
			return unpackTestJoin(unpackTestVarint(9, math.MaxUint64), unpackTestVarint(1, 1), unpackTestVarint(1, 2), unpackTestVarint(9, bodySize))
		}},
		// The shapes below are handed to proto.Unmarshal.
		{"compression", func(bodySize uint64) []byte {
			return unpackTestJoin(unpackTestBytes(7, unpackTestJoin(unpackTestVarint(1, 0), unpackTestVarint(2, bodySize))), unpackTestVarint(9, bodySize))
		}},
		{"unknown field", func(bodySize uint64) []byte {
			return unpackTestJoin(unpackTestVarint(100, 7), unpackTestVarint(9, bodySize))
		}},
		{"other wire type", func(bodySize uint64) []byte {
			return unpackTestJoin(unpackTestBytes(1, nil), unpackTestVarint(9, bodySize))
		}},
		{"truncated", func(uint64) []byte { return []byte{0x0a} }},
		{"truncated varint", func(uint64) []byte { return []byte{0x08, 0x80} }},
		{"invalid tag", func(uint64) []byte { return []byte{0x80} }},
		{"overflow", func(uint64) []byte { return append([]byte{0x20}, bytes.Repeat([]byte{0xff}, 10)...) }},
	}
	bodyShapes := []struct {
		name string
		body []byte
	}{
		{"empty", nil},
		{"request", unpackTestBytes(3, forward)},
		{"response", unpackTestBytes(4, forward)},
		{"reverse order", unpackTestBytes(3, unpackTestJoin(
			unpackTestVarint(5, 1), unpackTestBytes(4, packTestBytes(content)), unpackTestBytes(3, unpackTestPacked(3, 2, 1)),
			unpackTestVarint(2, 0x5678), unpackTestVarint(1, 0x1234)))},
		{"no content", unpackTestBytes(3, unpackTestJoin(unpackTestVarint(1, 5), unpackTestVarint(2, 6)))},
		{"empty content", unpackTestBytes(3, unpackTestBytes(4, nil))},
		{"empty forward data", unpackTestBytes(3, nil)},
		{"wide integers", unpackTestBytes(3, unpackTestJoin(
			unpackTestVarint(1, math.MaxUint64), unpackTestVarint(2, math.MaxUint64), unpackTestBytes(3, unpackTestPacked(math.MaxUint64, 1<<63)),
			unpackTestVarint(5, 1<<40+7)))},
		{"single-entry router", unpackTestBytes(3, unpackTestJoin(unpackTestVarint(3, 1), unpackTestVarint(3, 2)))},
		{"router both ways", unpackTestBytes(3, unpackTestJoin(
			unpackTestBytes(3, unpackTestPacked(1, 2)), unpackTestVarint(3, 3), unpackTestBytes(3, nil)))},
		{"empty packed router", unpackTestBytes(3, unpackTestBytes(3, nil))},
		{"repeated field", unpackTestBytes(3, unpackTestJoin(unpackTestVarint(1, 1), unpackTestVarint(1, 2)))},
		{"last content empty", unpackTestBytes(4, unpackTestJoin(forward, unpackTestBytes(4, nil)))},
		{"last content wins", unpackTestBytes(3, unpackTestJoin(forward, unpackTestBytes(4, []byte{42})))},
		{"mixed router", unpackTestBytes(4, unpackTestJoin(unpackTestVarint(3, 0), unpackTestBytes(3, unpackTestPacked(128, 1)),
			unpackTestBytes(3, nil), unpackTestVarint(3, math.MaxUint64), unpackTestBytes(3, unpackTestPacked(2))))},
		// The shapes below are handed to proto.Unmarshal.
		{"unknown field in the forward data", unpackTestBytes(3, unpackTestJoin(forward, unpackTestVarint(15, 1)))},
		{"other wire type in the forward data", unpackTestBytes(3, unpackTestJoin(forward, unpackTestVarint(4, 1)))},
		{"from as bytes", unpackTestBytes(4, unpackTestBytes(1, nil))},
		{"router as fixed32", unpackTestBytes(4, []byte{0x1d, 1, 2, 3, 4})},
		{"truncated field tag", unpackTestBytes(3, []byte{0x80})},
		{"truncated flags", unpackTestBytes(3, []byte{0x28, 0x80})},
		{"truncated router length", unpackTestBytes(3, []byte{0x1a, 0x80})},
		{"truncated packed router", unpackTestBytes(3, unpackTestBytes(3, []byte{1, 0x80}))},
		{"truncated unpacked router", unpackTestBytes(4, []byte{0x18, 0x80})},
		{"truncated content", unpackTestBytes(3, []byte{0x22, 2, 1})},
		{"overflowing router", unpackTestBytes(3, unpackTestBytes(3, bytes.Repeat([]byte{0xff}, 10)))},
		{"unknown field in the body", unpackTestJoin(unpackTestBytes(3, forward), unpackTestVarint(100, 1))},
		{"request then response", unpackTestJoin(unpackTestBytes(3, forward), unpackTestBytes(4, forward))},
		{"request twice", unpackTestJoin(unpackTestBytes(3, forward), unpackTestBytes(3, unpackTestVarint(3, 99)))},
		{"response then request", unpackTestJoin(unpackTestBytes(4, forward), unpackTestBytes(3, nil))},
		{"node ping", unpackTestBytes(7, unpackTestVarint(1, 1234))},
		{"zero tag", []byte{0}},
		{"truncated length", unpackTestBytes(3, forward)[:len(forward)+1]},
	}
	// The shapes the fast decoders take; every other shape above has to be handed over.
	fastHeads := map[string]bool{
		"empty": true, "integers": true, "negative integers": true, "positive result": true, "wide integers": true, "repeated field": true,
	}
	fastBodies := map[string]bool{
		"request": true, "response": true, "reverse order": true, "no content": true, "empty content": true,
		"empty forward data": true, "wide integers": true, "single-entry router": true, "router both ways": true,
		"empty packed router": true, "repeated field": true,
		"last content empty": true, "last content wins": true, "mixed router": true,
	}
	for _, headShape := range headShapes {
		for _, bodyShape := range bodyShapes {
			for _, alias := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/alias=%v", headShape.name, bodyShape.name, alias), func(t *testing.T) {
					ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
					headBytes := headShape.head(uint64(len(bodyShape.body)))
					wire := unpackTestFrame(t, headBytes, bodyShape.body)
					wantCode, wantHead, wantBody := unpackTestReference(wire, packTestMaxBodySize)

					// A comparison alone would also pass if the fast decoders never ran.
					require.Equal(t, fastHeads[headShape.name], decodeMessageHead(&protocol.MessageHead{}, headBytes), "is the head taken")
					require.Equal(t, fastBodies[bodyShape.name], decodeForwardData(&protocol.MessageBody{}, bodyShape.body, alias), "is the body taken")

					got := types.NewMessage()
					requireUnpackTestSame(t, ctx.unpackMessage(got, wire, packTestMaxBodySize, alias), got, wantCode, wantHead, wantBody)
					if wantCode != error_code.EN_ATBUS_ERR_SUCCESS {
						return
					}
					// A message that was used before does not leave anything behind.
					stale := types.NewMessage()
					stale.MutableHead().Version, stale.MutableHead().Type = 99, 99
					stale.MutableHead().MutableCrypto().Iv = []byte{1}
					stale.MutableHead().MutableCompression().OriginalSize = 123
					stale.MutableHead().MutableAudp().PacketNumber = 42
					stale.MutableHead().ProtoReflect().SetUnknown(unpackTestVarint(100, 2))
					stale.MutableBody().MutableDataTransformReq().Content = []byte{1, 2, 3}
					stale.MutableBody().ProtoReflect().SetUnknown(unpackTestVarint(100, 3))
					requireUnpackTestSame(t, ctx.unpackMessage(stale, wire, packTestMaxBodySize, alias), stale, wantCode, wantHead, wantBody)
				})
			}
		}
	}
}

// Keep the fixtures in sync with the generated schema, including fields the fast path skips.
func requireUnpackAllFields(t *testing.T, msg proto.Message) {
	t.Helper()
	m := msg.ProtoReflect()
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		require.True(t, m.Has(field), "missing test value for %s", field.FullName())
	}
}

// Exercise every message_body alternative with bytes written by the generated encoder.
func TestUnpackMessageAllFieldsMatchProto(t *testing.T) {
	ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
	fields := (&protocol.MessageBody{}).ProtoReflect().Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		t.Run(string(field.Name()), func(t *testing.T) {
			body := &protocol.MessageBody{}
			member := body.ProtoReflect().Mutable(field).Message().Interface()
			switch data := member.(type) {
			case *protocol.ForwardData:
				data.From, data.To = math.MaxUint64, 1<<63
				data.Router = []uint64{0, 127, 128, math.MaxUint64}
				data.Content, data.Flags = []byte{0, 0xff, 1}, math.MaxUint32
				requireUnpackAllFields(t, data)
			case *protocol.CustomCommandData:
				data.From = 42
				data.Commands = []*protocol.CustomCommandArgv{{Arg: []byte{1, 2}}}
			case *protocol.RegisterData:
				data.BusId = 123
				data.Labels = map[string]string{"zone": "a", "type": "b"}
			case *protocol.PingData:
				data.TimePoint = -123
			case *protocol.HandshakeConfirmData:
				data.Sequence = math.MaxUint64
			case *protocol.AudpPacket:
				data.MutableData().Sid = 42
			default:
				t.Fatalf("add test data for %s", field.FullName())
			}
			bodyBytes, err := proto.Marshal(body)
			require.NoError(t, err)
			head := &protocol.MessageHead{
				Version: math.MinInt32, Type: math.MaxInt32, ResultCode: math.MinInt32,
				Sequence: math.MaxUint64, SourceBusId: 1 << 63, BodySize: uint64(len(bodyBytes)),
			}
			for _, metadata := range []bool{false, true} {
				if metadata {
					// A NONE algorithm exercises the metadata without altering the body bytes.
					head.Crypto = &protocol.MessageHeadCrypto{Iv: []byte{1}, Aad: []byte{2}}
					head.Compression = &protocol.MessageHeadCompression{OriginalSize: head.BodySize}
					head.Audp = &protocol.AudpLongHeader{
						DestinationCid: []byte{1}, SourceCid: []byte{2}, AttemptNonce: []byte{3}, PacketNumber: math.MaxUint32,
					}
					requireUnpackAllFields(t, head)
				}
				headBytes, err := proto.Marshal(head)
				require.NoError(t, err)
				wire := unpackTestFrame(t, headBytes, bodyBytes)
				wantCode, wantHead, wantBody := unpackTestReference(wire, packTestMaxBodySize)
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, wantCode)
				require.Equal(t, !metadata, decodeMessageHead(&protocol.MessageHead{}, headBytes))
				_, isForward := member.(*protocol.ForwardData)
				for _, alias := range []bool{false, true} {
					require.Equal(t, isForward, decodeForwardData(&protocol.MessageBody{}, bodyBytes, alias))
					msg := &types.Message{}
					var code error_code.ErrorType
					if alias {
						code = ctx.unpackMessage(msg, wire, packTestMaxBodySize, true)
					} else {
						code = ctx.UnpackMessage(msg, wire, packTestMaxBodySize)
					}
					requireUnpackTestSame(t, code, msg, wantCode, wantHead, wantBody)
				}
			}
		})
	}
}

// None of these fields uses fixed64. Protobuf preserves the mismatched wire type as
// unknown data, including when the field number would otherwise select a fast path.
func TestUnpackMessagePreservesMismatchedFields(t *testing.T) {
	ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
	for _, msg := range []proto.Message{&protocol.MessageHead{}, &protocol.MessageBody{}, &protocol.ForwardData{}} {
		fields := msg.ProtoReflect().Descriptor().Fields()
		for i := 0; i < fields.Len(); i++ {
			field := fields.Get(i)
			t.Run(string(field.FullName()), func(t *testing.T) {
				raw := protowire.AppendFixed64(protowire.AppendTag(nil, field.Number(), protowire.Fixed64Type), 42)
				var head []byte
				body := unpackTestForward(3)
				switch msg.(type) {
				case *protocol.MessageHead:
					head = raw
				case *protocol.MessageBody:
					body = append(body, raw...)
				case *protocol.ForwardData:
					body = unpackTestBytes(3, append(unpackTestForwardData(3), raw...))
				}
				wire := unpackTestFrame(t, append(head, unpackTestVarint(9, uint64(len(body)))...), body)
				wantCode, wantHead, wantBody := unpackTestReference(wire, packTestMaxBodySize)
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, wantCode)
				for _, alias := range []bool{false, true} {
					got := types.NewMessage()
					code := ctx.unpackMessage(got, wire, packTestMaxBodySize, alias)
					requireUnpackTestSame(t, code, got, wantCode, wantHead, wantBody)
				}
			})
		}
	}
}

// Falling back after several valid fields must leave the caller's original message intact.
func TestDecodeMessageFallbackKeepsDestination(t *testing.T) {
	head := &protocol.MessageHead{Sequence: 99}
	headBefore := proto.Clone(head)
	for _, extra := range [][]byte{unpackTestBytes(6, nil), unpackTestBytes(7, nil), unpackTestBytes(10, nil),
		unpackTestVarint(100, 42), {0x08, 0x80}} {
		require.False(t, decodeMessageHead(head, unpackTestJoin(unpackTestVarint(4, 2), extra)))
		require.True(t, proto.Equal(headBefore, head))
	}

	body := &protocol.MessageBody{}
	body.MutableNodePingReq().TimePoint = 99
	bodyBefore := proto.Clone(body)
	for _, extra := range [][]byte{unpackTestVarint(100, 42), {0x18}, {0x22, 0x80}} {
		wire := unpackTestBytes(4, unpackTestJoin(unpackTestForwardData(16), extra))
		for _, alias := range []bool{false, true} {
			require.False(t, decodeForwardData(body, wire, alias))
			require.True(t, proto.Equal(bodyBefore, body))
		}
	}
}

// A router tag without its value is a truncated varint, even at the end of a message.
func TestUnpackDataTransformMissingRouterValue(t *testing.T) {
	for _, field := range []protowire.Number{3, 4} {
		forward := protowire.AppendTag(unpackTestForwardData(1), 3, protowire.VarintType)
		body := unpackTestBytes(field, forward)
		wire := unpackTestFrame(t, unpackTestVarint(9, uint64(len(body))), body)
		wantCode, _, _ := unpackTestReference(wire, packTestMaxBodySize)
		require.Equal(t, error_code.EN_ATBUS_ERR_UNPACK, wantCode)

		ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
		for _, alias := range []bool{false, true} {
			got := ctx.unpackMessage(types.NewMessage(), wire, packTestMaxBodySize, alias)
			assert.Equal(t, wantCode, got, "field=%d alias=%v", field, alias)
		}
	}
}

// An empty body must replace a previous oneof and any unknown fields on a reused message.
func TestUnpackMessageClearsPreviousBody(t *testing.T) {
	ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
	for _, head := range [][]byte{nil, unpackTestVarint(9, 0), unpackTestBytes(10, nil)} {
		wire := unpackTestFrame(t, head, nil)
		wantCode, wantHead, wantBody := unpackTestReference(wire, packTestMaxBodySize)
		for _, alias := range []bool{false, true} {
			msg := types.NewMessage()
			msg.MutableBody().MutableDataTransformRsp().Content = []byte{1}
			msg.MutableBody().ProtoReflect().SetUnknown(unpackTestVarint(100, 1))

			code := ctx.unpackMessage(msg, wire, packTestMaxBodySize, alias)
			requireUnpackTestSame(t, code, msg, wantCode, wantHead, wantBody)
		}
	}
}

func FuzzUnpackDataTransformMatchesProto(f *testing.F) {
	f.Add(unpackTestVarint(9, 3), unpackTestBytes(3, []byte{0x18}), true)
	f.Add(unpackTestVarint(9, 4), unpackTestBytes(4, unpackTestVarint(3, 1)), false)
	f.Add(unpackTestVarint(1, 6), unpackTestForward(16), false)
	f.Add(unpackTestVarint(9, 4), unpackTestBytes(3, nil), true)
	f.Add(unpackTestBytes(7, unpackTestJoin(unpackTestVarint(1, 0), unpackTestVarint(2, 0))), []byte{0x1a, 0x02, 0x08, 0x01}, false)
	f.Add([]byte{0xff}, []byte{0xff, 0xff}, true)
	f.Fuzz(func(t *testing.T, head, body []byte, alias bool) {
		ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
		// Keep one frame internally consistent so mutations reach the nested decoder.
		wrapped := unpackTestBytes(3, body)
		for _, wire := range [][]byte{
			unpackTestFrame(t, head, body),
			unpackTestFrame(t, unpackTestVarint(9, uint64(len(wrapped))), wrapped),
		} {
			wantCode, wantHead, wantBody := unpackTestReference(wire, packTestMaxBodySize)
			if wantHead != nil && (wantHead.GetCrypto().GetAlgorithm() != protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_NONE ||
				wantHead.GetCompression().GetType() != protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_NONE) {
				continue // the reference can neither decrypt nor decompress
			}
			got := types.NewMessage()
			requireUnpackTestSame(t, ctx.unpackMessage(got, wire, packTestMaxBodySize, alias), got, wantCode, wantHead, wantBody)
		}
	})
}

// TestUnpackDataTransformAliasedContent checks which buffer the content of a data-transform
// body belongs to: with alias set it is the frame, and appending to it leaves the frame alone.
func TestUnpackDataTransformAliasedContent(t *testing.T) {
	for _, size := range []int{0, 1, 200, 1024, 307200} {
		for _, alias := range []bool{false, true} {
			t.Run(fmt.Sprintf("payload=%d/alias=%v", size, alias), func(t *testing.T) {
				ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
				body := unpackTestForward(size)
				wire := unpackTestFrame(t, unpackTestJoin(unpackTestVarint(1, 6), unpackTestVarint(9, uint64(len(body)))), body)

				msg := types.NewMessage()
				require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, ctx.unpackMessage(msg, wire, packTestMaxBodySize, alias))
				content := msg.GetBody().GetDataTransformReq().GetContent()
				require.True(t, bytes.Equal(packTestBytes(size), content))

				for i := range wire {
					wire[i] ^= 0xff
				}
				assert.Equal(t, alias && size > 0, !bytes.Equal(packTestBytes(size), content), "does the content follow a change of the frame")

				// Appending to the content must not reach the bytes around it in the frame.
				flipped := bytes.Clone(wire)
				grown := append(content, 0xaa)
				require.Len(t, grown, size+1)
				assert.Equal(t, flipped, wire)
			})
		}
	}
}

// TestNodeReceivedContentOutlivesDispatch keeps the content the node hands to the receive
// callback, without copying it, while more messages arrive: a received content refers to the
// buffer of its event, which nothing else uses once the message is dispatched.
func TestNodeReceivedContentOutlivesDispatch(t *testing.T) {
	const (
		cipherNone    = protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_NONE
		compactNone   = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_NONE
		cipherAESGCM  = protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_AES_128_GCM
		compactLZ4    = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_LZ4
		compactZstd   = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZSTD
		compactZlib   = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_ZLIB
		compactSnappy = protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_SNAPPY
	)
	cases := []struct {
		name        string
		cipher      protocol.ATBUS_CRYPTO_ALGORITHM_TYPE
		compression protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE
	}{
		{"plaintext", cipherNone, compactNone},
		{"aes-128-gcm", cipherAESGCM, compactNone},
		{"lz4", cipherNone, compactLZ4},
		{"zstd", cipherNone, compactZstd},
		{"zlib", cipherNone, compactZlib},
		{"snappy", cipherNone, compactSnappy},
		{"aes-128-gcm+lz4", cipherAESGCM, compactLZ4},
	}
	// The first three fit into the read buffer of a connection, the others need a buffer of their own.
	sizes := []int{1, 200, 1024, io_stream.DataSmallSize - 128, io_stream.DataSmallSize + 128, 200 * 1024}
	// Every content that is kept has the messages of the later rounds processed after it.
	const rounds = 3

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var conf types.NodeConfigure
			types.SetDefaultNodeConfigure(&conf)
			conf.CryptoKeyExchangeType = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE
			conf.CryptoAllowAlgorithms = nil
			if tc.cipher != cipherNone {
				conf.CryptoKeyExchangeType = protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_X25519
				conf.CryptoAllowAlgorithms = []protocol.ATBUS_CRYPTO_ALGORITHM_TYPE{tc.cipher}
			}
			conf.CompressionAllowAlgorithms = nil
			if tc.compression != compactNone {
				conf.CompressionAllowAlgorithms = []protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE{tc.compression}
			}

			var receiver, sender Node
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Init(0x200000001, &conf))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Listen(reserveTCPListenAddress(t)))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, receiver.Start())
			t.Cleanup(func() { receiver.Reset() })
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Init(0x200000002, &conf))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Listen(reserveTCPListenAddress(t)))
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Start())
			t.Cleanup(func() { sender.Reset() })
			require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.Connect(receiver.GetListenList()[0].GetAddress()))
			waitForNodeCondition(t, 8*time.Second, func() bool {
				return sender.IsEndpointAvailable(receiver.GetId()) && receiver.IsEndpointAvailable(sender.GetId())
			}, &receiver, &sender)

			var mutex sync.Mutex
			var kept [][]byte
			receiver.SetEventHandleOnForwardRequest(func(_ types.Node, _ types.Endpoint, _ types.Connection,
				_ *types.Message, content []byte) error_code.ErrorType {
				mutex.Lock()
				kept = append(kept, content)
				mutex.Unlock()
				return error_code.EN_ATBUS_ERR_SUCCESS
			})

			for round := 0; round < rounds; round++ {
				for _, size := range sizes {
					require.Equal(t, error_code.EN_ATBUS_ERR_SUCCESS, sender.SendData(receiver.GetId(), 10001, packTestBytes(size)))
				}
			}
			waitForNodeCondition(t, 30*time.Second, func() bool {
				mutex.Lock()
				defer mutex.Unlock()
				return len(kept) == rounds*len(sizes)
			}, &receiver, &sender)

			mutex.Lock()
			defer mutex.Unlock()
			require.Len(t, kept, rounds*len(sizes))
			for _, content := range kept {
				assert.True(t, bytes.Equal(packTestBytes(len(content)), content), "%s: a kept content of %d bytes", tc.name, len(content))
			}
		})
	}
}

// BenchmarkUnpackDataTransform measures UnpackMessage on a plaintext data_transform_req, with
// the content copied and with it aliased.
func BenchmarkUnpackDataTransform(b *testing.B) {
	for _, size := range []int{200, 1024, 8192, 307200} {
		for _, alias := range []bool{false, true} {
			b.Run(fmt.Sprintf("payload=%d/alias=%v", size, alias), func(b *testing.B) {
				ctx := NewConnectionContext(protocol.ATBUS_CRYPTO_KEY_EXCHANGE_TYPE_ATBUS_CRYPTO_KEY_EXCHANGE_NONE)
				block, code := ctx.PackMessage(packTestMessage(size), 5, packTestMaxBodySize)
				require.Equal(b, error_code.EN_ATBUS_ERR_SUCCESS, code)
				wire := bytes.Clone(block.UsedSpan())
				msg := types.NewMessage()
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if code := ctx.unpackMessage(msg, wire, packTestMaxBodySize, alias); code != error_code.EN_ATBUS_ERR_SUCCESS {
						b.Fatal(code)
					}
				}
			})
		}
	}
}
