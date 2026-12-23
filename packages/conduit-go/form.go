package conduitgo

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
)

// formField is one entry of a form: text, or a file when file is set.
type formField struct {
	name string
	text string
	file *formFile
}

type formFile struct {
	data        []byte
	filename    string
	contentType string
}

// newFormField converts one value. Any object with a base64 key is meant as a file;
// other objects have no form encoding.
func newFormField(key, name string, value any) (formField, error) {
	object, isObject := value.(map[string]any)
	_, isArray := value.([]any)
	_, isFile := object["base64"]
	if isArray || (isObject && !isFile) {
		return formField{}, fmt.Errorf("form field %q must be a scalar, a file, or an array of them", key)
	}
	if !isObject {
		return formField{name: name, text: jsonScalar(value)}, nil
	}

	file := &formFile{filename: "file", contentType: "application/octet-stream"}
	for _, k := range slices.Sorted(maps.Keys(object)) {
		text, isText := object[k].(string)
		switch k {
		case "base64":
			data, ok := decodeBase64(object[k])
			if !ok {
				return formField{}, fmt.Errorf("form file %q: base64 must be a base64 string", key)
			}
			file.data = data
		case "filename":
			if !isText {
				return formField{}, fmt.Errorf("form file %q: filename must be a string", key)
			}
			file.filename = text
		case "content_type":
			if !isText || strings.ContainsAny(text, "\r\n") {
				return formField{}, fmt.Errorf("form file %q: content_type must be a string on one line", key)
			}
			file.contentType = text
		default:
			return formField{}, fmt.Errorf("form file %q has an unknown key %q", key, k)
		}
	}
	return formField{name: name, file: file}, nil
}

// escapeName escapes a name the way browsers do.
var escapeName = strings.NewReplacer("\r", "%0D", "\n", "%0A", `"`, "%22")

// encodeForm renders an object as a form: URL-encoded, or multipart if any value is a
// file. Fields are sorted by name.
func encodeForm(form map[string]any) ([]byte, string, error) {
	var fields []formField
	hasFile := false
	for key, value := range form {
		name, items := key, []any{value}
		if arr, ok := value.([]any); ok {
			name, items = strings.TrimSuffix(key, "[]")+"[]", arr
		}
		for _, item := range items {
			field, err := newFormField(key, name, item)
			if err != nil {
				return nil, "", err
			}
			hasFile = hasFile || field.file != nil
			fields = append(fields, field)
		}
	}
	slices.SortStableFunc(fields, func(a, b formField) int { return cmp.Compare(a.name, b.name) })

	if !hasFile {
		values := url.Values{}
		for _, f := range fields {
			values.Add(f.name, f.text)
		}
		return []byte(values.Encode()), "application/x-www-form-urlencoded", nil
	}

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		header := textproto.MIMEHeader{}
		disposition := fmt.Sprintf(`form-data; name="%s"`, escapeName.Replace(f.name))
		data := []byte(f.text)
		if f.file != nil {
			disposition += fmt.Sprintf(`; filename="%s"`, escapeName.Replace(f.file.filename))
			header.Set("Content-Type", f.file.contentType)
			data = f.file.data
		}
		header.Set("Content-Disposition", disposition)
		part, err := w.CreatePart(header)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(data); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}
