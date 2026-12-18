// Package kicadapi serves KiCad's HTTP library API (v1) under /kicad-api/v1.
package kicadapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"kidra/internal/parts"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

type CategoryDto struct {
	Id          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type PartDto struct {
	Id                string      `json:"id"`
	Name              string      `json:"name"`
	Description       string      `json:"description,omitempty"`
	Fields            fieldObject `json:"fields"`
	ExcludeFromBom    string      `json:"exclude_from_bom"`
	ExcludeFromBoard  string      `json:"exclude_from_board"`
	Symbol            string      `json:"symbolIdStr,omitempty"`
	FootprintIdString string      `json:"footprint,omitempty"`
	Keywords          string      `json:"keywords,omitempty"`
}

type Field struct {
	Value   string `json:"value"`
	Visible string `json:"visible,omitempty"`
}

// fieldObject encodes the builder's ordered fields as the JSON object KiCad expects
// ({"name": {"value", "visible"}}), keeping the order.
type fieldObject parts.Fields

func (fields fieldObject) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, field := range fields {
		if i > 0 {
			buf.WriteByte(',')
		}
		name, err := json.Marshal(field.Name)
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(Field{Value: field.Value, Visible: strconv.FormatBool(field.Visible)})
		if err != nil {
			return nil, err
		}
		buf.Write(name)
		buf.WriteByte(':')
		buf.Write(body)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

type KiCadEndpoint struct {
	Categories string `json:"categories"`
	Parts      string `json:"parts"`
}

// Register registers the API v1 endpoints for the KiCad API.
func Register(app core.App) {

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {

		// Register the API v1 endpoints
		se.Router.GET("/kicad-api/v1/", func(e *core.RequestEvent) error {

			var kicadEndpoints = KiCadEndpoint{}

			return e.JSON(http.StatusOK, kicadEndpoints)
		})

		// Register the categories endpoint which returns all categories in JSON format.
		se.Router.GET("/kicad-api/v1/categories.json", func(e *core.RequestEvent) error {

			categoryRecords, err := app.FindAllRecords("categories")

			if err != nil {
				return e.String(http.StatusInternalServerError, "Failed to fetch categories")
			}
			var categoriesDto = make([]CategoryDto, len(categoryRecords))
			for i := 0; i < len(categoryRecords); i++ {
				var categoryDto CategoryDto
				categoryDto.Id = categoryRecords[i].Id
				categoryDto.Name = categoryRecords[i].GetString("name")
				categoryDto.Description = categoryRecords[i].GetString("description")
				categoriesDto[i] = categoryDto
			}

			return e.JSON(http.StatusOK, categoriesDto)
		})

		// Register the parts endpoint which returns all parts in a given category in JSON format.
		se.Router.GET("/kicad-api/v1/parts/category/{id}", func(e *core.RequestEvent) error {

			categoryId := e.Request.PathValue("id")

			// Kicad requests {id}.json, which is not possible to register in pocketbase,
			// so we need to remove the .json suffix from the id.
			categoryId = strings.TrimSuffix(categoryId, ".json")

			partsRecords, err := app.FindRecordsByFilter("parts", "category = {:categoryId} && status = 'Active'", "", 0, 0, dbx.Params{"categoryId": categoryId})

			if err != nil {
				return e.String(http.StatusInternalServerError, "Failed to fetch parts")
			}
			var partsDto = make([]PartDto, len(partsRecords))
			for i := 0; i < len(partsRecords); i++ {

				partDto, err := PartRecordToDto(partsRecords[i], app, requestBaseURL(e.Request))
				if err != nil {
					app.Logger().Error("kicad-api: converting part failed", "part", partsRecords[i].Id, "error", err)
					return e.String(http.StatusInternalServerError, "Failed to convert part to DTO")
				}

				partsDto[i] = partDto
			}

			return e.JSON(http.StatusOK, partsDto)
		})

		// Register the part endpoint which returns a single part by its ID in JSON format.
		se.Router.GET("/kicad-api/v1/parts/{id}", func(e *core.RequestEvent) error {
			partId := e.Request.PathValue("id")

			// Kicad requests {id}.json, which is not possible to register in pocketbase,
			// so we need to remove the .json suffix from the id.
			partId = strings.TrimSuffix(partId, ".json")

			partRecord, err := app.FindRecordById("parts", partId)
			if errors.Is(err, sql.ErrNoRows) {
				return e.String(http.StatusNotFound, "Part not found")
			}
			if err != nil {
				return e.String(http.StatusInternalServerError, "Failed to fetch part")
			}
			partDto, err := PartRecordToDto(partRecord, app, requestBaseURL(e.Request))
			if err != nil {
				app.Logger().Error("kicad-api: converting part failed", "part", partId, "error", err)
				return e.String(http.StatusInternalServerError, "Failed to convert part to DTO")
			}

			return e.JSON(http.StatusOK, partDto)
		})

		// The datasheet links of the part fields (see datasheetURL).
		se.Router.GET("/kicad-api/v1/datasheets/{id}/{filename}", func(e *core.RequestEvent) error {
			return serveDatasheet(e)
		})

		return se.Next()
	})
}

// partExpandKeys are the relations PartRecordToDto reads.
var partExpandKeys = append([]string{"symbol", "symbol.library", "footprint", "footprint.library"}, parts.PartFieldExpand...)

// PartRecordToDto converts a part record to a PartDto, fetching related symbol and footprint information.
// baseURL (scheme://host of the incoming request) is used for the datasheet file URL.
// Missing relations (no manufacturer, symbol, footprint, datasheet...) are skipped.
func PartRecordToDto(partRecord *core.Record, app core.App, baseURL string) (PartDto, error) {
	var partDto PartDto
	partDto.Id = partRecord.Id
	partDto.Name = partRecord.Id
	partDto.Description = partRecord.GetString("description")
	partDto.ExcludeFromBom = partRecord.GetString("excludeFromBom")
	partDto.ExcludeFromBoard = partRecord.GetString("excludeFromBoard")
	if failed := app.ExpandRecord(partRecord, partExpandKeys, nil); len(failed) > 0 {
		var errs []error
		for key, err := range failed {
			errs = append(errs, fmt.Errorf("expand %s: %w", key, err))
		}
		return partDto, errors.Join(errs...)
	}

	if symbolRecord := partRecord.ExpandedOne("symbol"); symbolRecord != nil {
		partDto.Symbol = libraryQualifiedName(symbolRecord)
	}

	// KiCad matches field names case-insensitively; "Footprint" is its canonical name.
	var footprint, datasheet string
	if footprintRecord := partRecord.ExpandedOne("footprint"); footprintRecord != nil {
		footprint = libraryQualifiedName(footprintRecord)
	}
	if datasheetRecord := partRecord.ExpandedOne("datasheet"); datasheetRecord != nil {
		datasheet = datasheetURL(baseURL, datasheetRecord)
	}

	input := parts.FieldInputFromRecord(partRecord, app, footprint, datasheet)
	partDto.Keywords = parts.Keywords(input.Tags)
	// KiCad takes the keywords from the top-level "keywords"; as a field, ki_keywords would
	// become an extra field on placed symbols. Generated library symbols keep it (Phase B).
	var fields parts.Fields
	for _, field := range parts.BuildFields(input) {
		if field.Name != "ki_keywords" {
			fields = append(fields, field)
		}
	}
	partDto.Fields = fieldObject(fields)
	return partDto, nil
}

// libraryQualifiedName returns "<library>:<name>" for a symbol/footprint record with
// an expanded library, or just the name when the library is missing.
func libraryQualifiedName(record *core.Record) string {
	if library := record.ExpandedOne("library"); library != nil {
		return library.GetString("name") + ":" + record.GetString("name")
	}
	return record.GetString("name")
}

// requestBaseURL returns scheme://host of the request, honouring reverse-proxy
// headers (X-Forwarded-Proto / X-Forwarded-Host).
func requestBaseURL(request *http.Request) string {
	scheme := "http"
	if request.TLS != nil {
		scheme = "https"
	}
	if forwarded := firstHeaderValue(request.Header.Get("X-Forwarded-Proto")); forwarded == "http" || forwarded == "https" {
		scheme = forwarded
	}
	host := request.Host
	if forwarded := firstHeaderValue(request.Header.Get("X-Forwarded-Host")); forwarded != "" {
		host = forwarded
	}
	return scheme + "://" + host
}

func firstHeaderValue(value string) string {
	first, _, _ := strings.Cut(value, ",")
	return strings.ToLower(strings.TrimSpace(first))
}

// datasheetURL returns the link KiCad gets for a part's datasheet attachment: the Kidra
// datasheet route for a stored file, else the attachment's `url` field.
//
// Attachment files are protected (they need a PocketBase file token), but KiCad opens the
// Datasheet field in the system browser without any login. The datasheet route serves
// only files that are a part's primary datasheet, i.e. what this API already hands out,
// never other attachments such as private 3D models.
func datasheetURL(baseURL string, record *core.Record) string {
	if fileName := record.GetString("file"); fileName != "" {
		return strings.TrimRight(baseURL, "/") + "/kicad-api/v1/datasheets/" +
			url.PathEscape(record.Id) + "/" + url.PathEscape(fileName)
	}
	return record.GetString("url")
}

// serveDatasheet serves GET /kicad-api/v1/datasheets/{id}/{filename}: the stored file of
// attachment {id} when it is of kind datasheet, its file is {filename} and at least one
// part has it as its primary datasheet. Anything else is a 404.
func serveDatasheet(e *core.RequestEvent) error {
	notFound := e.NotFoundError("Datasheet not found.", nil)
	record, err := e.App.FindRecordById("attachments", e.Request.PathValue("id"))
	if err != nil {
		return notFound
	}
	fileName := record.GetString("file")
	if fileName == "" || fileName != e.Request.PathValue("filename") || record.GetString("kind") != "datasheet" {
		return notFound
	}
	var count int
	err = e.App.DB().Select("count(*)").From("parts").
		Where(dbx.HashExp{"datasheet": record.Id}).Row(&count)
	if err != nil || count == 0 {
		return notFound
	}
	filesystem, err := e.App.NewFilesystem()
	if err != nil {
		return e.InternalServerError("", err)
	}
	defer filesystem.Close()
	e.Response.Header().Set("Cache-Control", "private, no-cache")
	if err := filesystem.Serve(e.Response, e.Request, record.BaseFilesPath()+"/"+fileName, fileName); err != nil {
		if e.Written() {
			return nil
		}
		return notFound
	}
	return nil
}
