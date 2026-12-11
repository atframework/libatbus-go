package libatbus_impl

import (
	buffer "github.com/atframework/libatbus-go/buffer"
	io_stream "github.com/atframework/libatbus-go/channel/io_stream"
	protocol "github.com/atframework/libatbus-go/protocol"
	types "github.com/atframework/libatbus-go/types"
	"google.golang.org/protobuf/encoding/protowire"
)

// dataTransformRequest describes the message that SendData originates, including its single router entry.
type dataTransformRequest struct {
	version  int32
	appType  int32
	sequence uint64
	from     uint64
	to       uint64
	flags    uint32
	content  []byte
}

func (r *dataTransformRequest) message() *types.Message {
	message := types.NewMessage()
	head := message.MutableHead()
	head.Version = r.version
	head.Type = r.appType
	head.Sequence = r.sequence
	head.SourceBusId = r.from

	body := message.MutableBody().MutableDataTransformReq()
	body.From = r.from
	body.To = r.to
	body.AppendRouter(r.from)
	body.Content = r.content
	body.Flags = r.flags
	return message
}

// tryPackPlainDataTransform returns nil when the generic packer should handle the request.
func (c *Connection) tryPackPlainDataTransform(r *dataTransformRequest, maxBodySize int) *buffer.StaticBufferBlock {
	if c.status != types.ConnectionState_Connected || c.ioStreamConnection == nil || c.connectionContext == nil {
		return nil
	}
	cc := c.connectionContext
	if cc.IsClosing() {
		return nil
	}

	// ForwardData fields 1–3 precede content and flags in the generated encoding.
	var prefixStorage [40]byte
	prefix := appendProtoVarint(prefixStorage[:0], 1, r.from)
	prefix = appendProtoVarint(prefix, 2, r.to)
	prefix = protowire.AppendTag(prefix, 3, protowire.BytesType)
	prefix = protowire.AppendVarint(prefix, uint64(protowire.SizeVarint(r.from)))
	prefix = protowire.AppendVarint(prefix, r.from)

	forwardSize := len(prefix)
	if len(r.content) != 0 {
		forwardSize += 1 + protowire.SizeBytes(len(r.content))
	}
	if r.flags != 0 {
		forwardSize += 1 + protowire.SizeVarint(uint64(r.flags))
	}
	bodySize := 1 + protowire.SizeBytes(forwardSize) // MessageBody.data_transform_req.
	compressionAlg, cryptoAlg := cc.messagePackAlgorithms(types.MessageBodyTypeDataTransformReq, bodySize)
	if compressionAlg != protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE_ATBUS_COMPRESSION_ALGORITHM_NONE ||
		cryptoAlg != protocol.ATBUS_CRYPTO_ALGORITHM_TYPE_ATBUS_CRYPTO_ALGORITHM_NONE ||
		exceedsMessageBodyLimit(maxBodySize, bodySize, len(r.content)) {
		return nil
	}

	var headStorage [55]byte
	head := appendProtoVarint(headStorage[:0], 1, uint64(int64(r.version)))
	head = appendProtoVarint(head, 2, uint64(int64(r.appType)))
	head = appendProtoVarint(head, 4, r.sequence)
	head = appendProtoVarint(head, 5, r.from)
	head = appendProtoVarint(head, 9, uint64(bodySize))
	headVintSize := buffer.VintEncodedSize(uint64(len(head)))
	block := allocateMessageBuffer(headVintSize+len(head)+bodySize, io_stream.MaxFrameHeaderSize)
	if block == nil {
		return nil
	}
	data := block.Data()
	pos := buffer.WriteVint(uint64(len(head)), data)
	pos += copy(data[pos:], head)

	body := protowire.AppendTag(data[pos:pos], 3, protowire.BytesType)
	body = protowire.AppendVarint(body, uint64(forwardSize))
	body = append(body, prefix...)
	if len(r.content) != 0 {
		body = protowire.AppendTag(body, 4, protowire.BytesType)
		body = protowire.AppendBytes(body, r.content)
	}
	body = appendProtoVarint(body, 5, uint64(r.flags))
	block.SetUsed(pos + len(body))
	return block
}

func appendProtoVarint(dst []byte, field protowire.Number, value uint64) []byte {
	if value == 0 {
		return dst
	}
	return protowire.AppendVarint(protowire.AppendTag(dst, field, protowire.VarintType), value)
}
