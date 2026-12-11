package libatbus_impl

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"sync"

	"github.com/atframework/atframe-utils-go/algorithm/compression"
	"github.com/klauspost/compress/zstd"

	protocol "github.com/atframework/libatbus-go/protocol"
)

const zstdMessageWindowSize = 1 << 20

// Encoders are shared by connections at the same level. Each write still emits a
// self-contained frame so it can be decoded by peers without previous messages.
var (
	zstdEncoders [zstd.SpeedBestCompression + 1]sync.Pool
	zlibEncoders [zlib.BestCompression + 1]sync.Pool
)

func compressMessageBody(algorithm protocol.ATBUS_COMPRESSION_ALGORITHM_TYPE, data []byte, level compression.Level) ([]byte, error) {
	if level == compression.LevelDefault {
		level = compression.LevelBalanced
	}
	adapter := compressionAlgorithmToAdapter(algorithm)
	switch adapter {
	case compression.AlgorithmZstd:
		mapped := compression.MapCompressionLevel(adapter, level)
		return compressZstdMessage(data, zstd.EncoderLevelFromZstd(mapped.Level))
	case compression.AlgorithmZlib:
		mapped := compression.MapCompressionLevel(adapter, level)
		return compressZlibMessage(data, mapped.Level)
	default:
		compressed, code := compression.Compress(adapter, data, level)
		switch code {
		case compression.ErrorCodeOk:
			return compressed, nil
		case compression.ErrorCodeNotSupport, compression.ErrorCodeDisabled:
			return nil, fmt.Errorf("%w: %s", ErrCompressionNotSupported, compressionAlgorithmString(algorithm))
		default:
			return nil, fmt.Errorf("%w: %s", ErrCompressionFailed, compressionAlgorithmString(algorithm))
		}
	}
}

func compressZstdMessage(data []byte, level zstd.EncoderLevel) ([]byte, error) {
	pool := &zstdEncoders[level]
	encoder, _ := pool.Get().(*zstd.Encoder)
	if encoder == nil {
		var err error
		encoder, err = zstd.NewWriter(nil, zstd.WithEncoderLevel(level),
			zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(zstdMessageWindowSize))
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrCompressionFailed, err)
		}
	}

	output := encoder.EncodeAll(data, nil)
	pool.Put(encoder)
	return output, nil
}

func compressZlibMessage(data []byte, level int) ([]byte, error) {
	var output bytes.Buffer
	pool := &zlibEncoders[level]
	writer, _ := pool.Get().(*zlib.Writer)
	if writer == nil {
		var err error
		writer, err = zlib.NewWriterLevel(&output, level)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrCompressionFailed, err)
		}
	} else {
		writer.Reset(&output)
	}
	if _, err := writer.Write(data); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompressionFailed, err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompressionFailed, err)
	}
	writer.Reset(io.Discard)
	pool.Put(writer)
	return output.Bytes(), nil
}
