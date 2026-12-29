package threemf

import (
	"bytes"
	"fmt"
)

const pngSignature = "\x89PNG\r\n\x1a\n"

// Thumbnail returns the PNG picture of the plate with the given 1-based index in
// the 3MF at path.
func Thumbnail(path string, plate int, opts ...Option) ([]byte, error) {
	var out []byte
	err := withFile(path, opts, func(a *archive) error {
		for _, name := range []string{
			fmt.Sprintf("Metadata/plate_%d.png", plate),
			fmt.Sprintf("Metadata/plate_%d_small.png", plate),
		} {
			data, err := a.read(name)
			if err != nil {
				return err
			}
			if len(data) == 0 {
				continue
			}
			if !bytes.HasPrefix(data, []byte(pngSignature)) {
				return fmt.Errorf("%w: %s is not a PNG", ErrInvalid, name)
			}
			out = data
			return nil
		}
		return fmt.Errorf("%w: plate %d", ErrNoThumbnail, plate)
	})
	return out, err
}
