// Copyright 2026 atframework
//
// The wire format of UnpackMessage. A message head is six integer fields and a
// data-transform body is one forward_data; both are decoded here without the reflection
// of proto.Unmarshal. Anything else on the wire, a crypto or compression part, another
// body type or a field these decoders do not know, is left to proto.Unmarshal, which
// also keeps the unknown fields of a message that is forwarded.

package libatbus_impl

import (
	"math"

	protocol "github.com/atframework/libatbus-go/protocol"
	"google.golang.org/protobuf/encoding/protowire"
)

// Field numbers of message_head, of the data-transform members of message_body and of
// forward_data.
const (
	headFieldVersion    = 1
	headFieldType       = 2
	headFieldResultCode = 3
	headFieldSequence   = 4
	headFieldSource     = 5
	headFieldBodySize   = 9

	bodyFieldDataTransformReq = protowire.Number(protocol.MessageBody_EnMessageTypeID_DataTransformReq)
	bodyFieldDataTransformRsp = protowire.Number(protocol.MessageBody_EnMessageTypeID_DataTransformRsp)

	forwardFieldFrom    = 1
	forwardFieldTo      = 2
	forwardFieldRouter  = 3
	forwardFieldContent = 4
	forwardFieldFlags   = 5
)

// decodeMessageHead decodes the integer fields of a message head into it. It reports false
// and leaves the head alone when the head also has a crypto, compression or AUDP part, an
// unknown field, or is malformed; the caller then decodes it with proto.Unmarshal.
func decodeMessageHead(head *protocol.MessageHead, b []byte) bool {
	var (
		version, appType, resultCode    int32
		sequence, sourceBusID, bodySize uint64
	)
	for len(b) > 0 {
		field, wireType, tag := protowire.ConsumeTag(b)
		if tag < 0 || wireType != protowire.VarintType {
			return false
		}
		value, n := protowire.ConsumeVarint(b[tag:])
		if n < 0 {
			return false
		}
		b = b[tag+n:]
		switch field {
		case headFieldVersion:
			version = int32(value)
		case headFieldType:
			appType = int32(value)
		case headFieldResultCode:
			resultCode = int32(protowire.DecodeZigZag(value & math.MaxUint32))
		case headFieldSequence:
			sequence = value
		case headFieldSource:
			sourceBusID = value
		case headFieldBodySize:
			bodySize = value
		default:
			return false
		}
	}
	head.Reset()
	head.Version, head.Type, head.ResultCode = version, appType, resultCode
	head.Sequence, head.SourceBusId, head.BodySize = sequence, sourceBusID, bodySize
	return true
}

// decodeForwardData decodes a body that carries one forward_data, a data_transform_req or a
// data_transform_rsp, into body. It reports false and leaves the body alone for anything
// else. With alias set, the content is the matching range of b instead of a copy of it; the
// caller then has to keep b unchanged and in place while the message is used.
func decodeForwardData(body *protocol.MessageBody, b []byte, alias bool) bool {
	field, wireType, tag := protowire.ConsumeTag(b)
	if tag <= 0 || wireType != protowire.BytesType ||
		(field != bodyFieldDataTransformReq && field != bodyFieldDataTransformRsp) {
		return false
	}
	forwardData, n := protowire.ConsumeBytes(b[tag:])
	// Let proto.Unmarshal merge repeated messages and preserve unknown fields.
	if n <= 0 || tag+n != len(b) {
		return false
	}
	forward := &protocol.ForwardData{}
	if !decodeForwardDataFields(forward, forwardData, alias) {
		return false
	}
	body.Reset()
	if field == bodyFieldDataTransformReq {
		body.MessageType = &protocol.MessageBody_DataTransformReq{DataTransformReq: forward}
	} else {
		body.MessageType = &protocol.MessageBody_DataTransformRsp{DataTransformRsp: forward}
	}
	return true
}

// decodeForwardDataFields decodes the fields of a forward_data. The router gets a slice of
// its own: the node appends to it when it forwards the message.
func decodeForwardDataFields(forward *protocol.ForwardData, b []byte, alias bool) bool {
	for len(b) > 0 {
		field, wireType, n := protowire.ConsumeTag(b)
		if n < 0 {
			return false
		}
		b = b[n:]
		switch field {
		case forwardFieldFrom, forwardFieldTo, forwardFieldFlags:
			value, n := protowire.ConsumeVarint(b)
			if n < 0 || wireType != protowire.VarintType {
				return false
			}
			b = b[n:]
			switch field {
			case forwardFieldFrom:
				forward.From = value
			case forwardFieldTo:
				forward.To = value
			default:
				forward.Flags = uint32(value)
			}
		case forwardFieldRouter:
			// An unpacked tag requires exactly one value. A packed list may be empty.
			if wireType == protowire.VarintType {
				value, n := protowire.ConsumeVarint(b)
				if n < 0 {
					return false
				}
				forward.Router = append(forward.Router, value)
				b = b[n:]
				continue
			}
			if wireType != protowire.BytesType {
				return false
			}
			entries, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return false
			}
			b = b[n:]
			for len(entries) > 0 {
				value, n := protowire.ConsumeVarint(entries)
				if n < 0 {
					return false
				}
				forward.Router = append(forward.Router, value)
				entries = entries[n:]
			}
		case forwardFieldContent:
			content, n := protowire.ConsumeBytes(b)
			if n < 0 || wireType != protowire.BytesType {
				return false
			}
			switch {
			case len(content) == 0:
				// An empty bytes field leaves the content unset, as proto.Unmarshal does.
				forward.Content = nil
			case alias:
				// Appending to the content must not write into the buffer around it.
				forward.Content = content[:len(content):len(content)]
			default:
				forward.Content = append(make([]byte, 0, len(content)), content...)
			}
			b = b[n:]
		default:
			return false
		}
	}
	return true
}
