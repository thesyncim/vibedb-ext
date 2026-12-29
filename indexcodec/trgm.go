package indexcodec

// TrgmCatalogSidecarFilename is the JSON catalog filename for trigram sidecars.
const TrgmCatalogSidecarFilename = "trgm_indexes.json"

// TrgmMapMagic identifies SHA256-checksummed trigram docID map sidecars.
var TrgmMapMagic = [8]byte{'V', 'T', 'M', 'A', 'P', '0', '0', '1'}

// TrgmIndexMeta stores persistent metadata for one trigram sidecar index.
type TrgmIndexMeta struct {
	Table      string `json:"table"`
	Name       string `json:"name"`
	ColumnPath string `json:"column_path"`
	FileBase   string `json:"file_base"`
}

// TrgmCatalogFile is the versioned JSON catalog envelope for trigram indexes.
type TrgmCatalogFile struct {
	Version int             `json:"version"`
	Indexes []TrgmIndexMeta `json:"indexes,omitempty"`
}
