package server

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"drivedeck/backend/internal/database/dbqueries"
	"github.com/go-chi/chi/v5"
	"google.golang.org/api/drive/v3"
)

const maxUploadBytes int64 = 10 << 30

func (server *Server) createDriveFolder(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	account, ok := server.getActionAccount(writer, request)
	if !ok {
		return
	}
	var input struct {
		Name     string `json:"name"`
		ParentID string `json:"parentId"`
	}
	if !decodeJSON(writer, request, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 255 {
		writeError(writer, http.StatusBadRequest, "invalid_name", "Folder name must be between 1 and 255 characters.")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	service, err := server.driveService(ctx, account)
	if err != nil {
		server.writeFileDriveError(writer, account, err)
		return
	}
	folder := &drive.File{Name: input.Name, MimeType: "application/vnd.google-apps.folder"}
	if input.ParentID != "" {
		parent, err := service.Files.Get(input.ParentID).Fields("id,mimeType").Context(ctx).Do()
		if err != nil {
			server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
			return
		}
		if parent.MimeType != "application/vnd.google-apps.folder" {
			writeError(writer, http.StatusBadRequest, "invalid_parent", "The destination must be a folder in this account.")
			return
		}
		folder.Parents = []string{input.ParentID}
	}
	created, err := service.Files.Create(folder).Fields("id,name,mimeType,parents,size,modifiedTime,webViewLink,trashed").Context(ctx).Do()
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	item, err := server.cacheAndSerializeDriveFile(ctx, account, created)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Folder was created but metadata could not be cached.")
		return
	}
	writeJSON(writer, http.StatusCreated, item)
}

func (server *Server) uploadDriveFile(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	account, ok := server.getActionAccount(writer, request)
	if !ok {
		return
	}
	if request.ContentLength > maxUploadBytes+(1<<20) {
		writeError(writer, http.StatusRequestEntityTooLarge, "upload_too_large", "Uploads are limited to 10 GiB.")
		return
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		writeError(writer, http.StatusBadRequest, "invalid_upload", "Send a multipart upload with a file field.")
		return
	}
	reader, err := request.MultipartReader()
	if err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_upload", "Upload body is invalid.")
		return
	}
	var part *multipart.Part
	for {
		candidate, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			writeError(writer, http.StatusBadRequest, "invalid_upload", "Upload body is invalid.")
			return
		}
		if candidate.FormName() == "file" {
			part = candidate
			break
		}
		candidate.Close()
	}
	if part == nil {
		writeError(writer, http.StatusBadRequest, "missing_file", "Choose a file to upload.")
		return
	}
	defer part.Close()
	name := filepath.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
	if name == "." || name == "" {
		writeError(writer, http.StatusBadRequest, "missing_file_name", "The uploaded file needs a name.")
		return
	}
	contentType := part.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	temporary, err := os.CreateTemp("", "drivedeck-upload-*")
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "upload_unavailable", "Unable to stage this upload.")
		return
	}
	defer os.Remove(temporary.Name())
	defer temporary.Close()
	bytesCopied, err := io.Copy(temporary, io.LimitReader(part, maxUploadBytes+1))
	if err != nil {
		writeError(writer, http.StatusBadRequest, "upload_interrupted", "The upload could not be read completely.")
		return
	}
	if bytesCopied > maxUploadBytes {
		writeError(writer, http.StatusRequestEntityTooLarge, "upload_too_large", "Uploads are limited to 10 GiB.")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 2*time.Hour)
	defer cancel()
	service, err := server.driveService(ctx, account)
	if err != nil {
		server.writeFileDriveError(writer, account, err)
		return
	}
	metadata := &drive.File{Name: name}
	if parentID := request.URL.Query().Get("parentId"); parentID != "" {
		metadata.Parents = []string{parentID}
	}
	uploaded, err := service.Files.Create(metadata).Fields("id,name,mimeType,parents,size,modifiedTime,md5Checksum,webViewLink,trashed").ResumableMedia(ctx, temporary, bytesCopied, contentType).Do()
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	item, err := server.cacheAndSerializeDriveFile(ctx, account, uploaded)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Upload completed but metadata could not be cached.")
		return
	}
	writeJSON(writer, http.StatusCreated, item)
}

func (server *Server) updateDriveFile(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	account, ok := server.getActionAccount(writer, request)
	if !ok {
		return
	}
	var input struct {
		Name    *string `json:"name"`
		Trashed *bool   `json:"trashed"`
	}
	if !decodeJSON(writer, request, &input) {
		return
	}
	update := &drive.File{}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" || len(name) > 255 {
			writeError(writer, http.StatusBadRequest, "invalid_name", "Name must be between 1 and 255 characters.")
			return
		}
		update.Name = name
	}
	if input.Trashed != nil {
		update.Trashed = *input.Trashed
		update.ForceSendFields = append(update.ForceSendFields, "Trashed")
	}
	if input.Name == nil && input.Trashed == nil {
		writeError(writer, http.StatusBadRequest, "empty_update", "Provide a new name or trash state.")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	service, err := server.driveService(ctx, account)
	if err != nil {
		server.writeFileDriveError(writer, account, err)
		return
	}
	file, err := service.Files.Update(chi.URLParam(request, "fileId"), update).Fields("id,name,mimeType,parents,size,modifiedTime,md5Checksum,webViewLink,trashed").Context(ctx).Do()
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	item, err := server.cacheAndSerializeDriveFile(ctx, account, file)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "File was updated but metadata could not be cached.")
		return
	}
	writeJSON(writer, http.StatusOK, item)
}

func (server *Server) trashDriveFile(writer http.ResponseWriter, request *http.Request) {
	server.setFileTrashed(writer, request, true)
}
func (server *Server) restoreDriveFile(writer http.ResponseWriter, request *http.Request) {
	server.setFileTrashed(writer, request, false)
}

func (server *Server) moveDriveFile(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	account, ok := server.getActionAccount(writer, request)
	if !ok {
		return
	}
	var input struct {
		ParentID string `json:"parentId"`
	}
	if !decodeJSON(writer, request, &input) {
		return
	}
	fileID := chi.URLParam(request, "fileId")
	if input.ParentID == fileID {
		writeError(writer, http.StatusBadRequest, "invalid_move", "A folder cannot be moved into itself.")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	service, err := server.driveService(ctx, account)
	if err != nil {
		server.writeFileDriveError(writer, account, err)
		return
	}
	source, err := service.Files.Get(fileID).Fields("id,mimeType,parents").Context(ctx).Do()
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	if input.ParentID != "" {
		parent, err := service.Files.Get(input.ParentID).Fields("id,mimeType,parents").Context(ctx).Do()
		if err != nil {
			server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
			return
		}
		if parent.MimeType != "application/vnd.google-apps.folder" {
			writeError(writer, http.StatusBadRequest, "invalid_move", "Destination must be a folder in the same Drive account.")
			return
		}
		seen := make(map[string]struct{})
		queue := []string{parent.Id}
		for len(queue) > 0 {
			ancestorID := queue[0]
			queue = queue[1:]
			if ancestorID == fileID {
				writeError(writer, http.StatusBadRequest, "invalid_move", "A folder cannot be moved into itself or a descendant.")
				return
			}
			if _, exists := seen[ancestorID]; exists {
				continue
			}
			seen[ancestorID] = struct{}{}
			if len(seen) > 100 {
				writeError(writer, http.StatusBadRequest, "invalid_move", "Destination folder hierarchy is too deep.")
				return
			}
			ancestor, err := service.Files.Get(ancestorID).Fields("parents").Context(ctx).Do()
			if err != nil {
				server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
				return
			}
			queue = append(queue, ancestor.Parents...)
		}
	}
	update := &drive.File{}
	moveCall := service.Files.Update(fileID, update)
	if input.ParentID != "" {
		moveCall.AddParents(input.ParentID)
	}
	if len(source.Parents) > 0 {
		moveCall.RemoveParents(strings.Join(source.Parents, ","))
	}
	moved, err := moveCall.Fields("id,name,mimeType,parents,size,modifiedTime,md5Checksum,webViewLink,trashed").Context(ctx).Do()
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	item, err := server.cacheAndSerializeDriveFile(ctx, account, moved)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "File was moved but metadata could not be cached.")
		return
	}
	writeJSON(writer, http.StatusOK, item)
}

func (server *Server) setFileTrashed(writer http.ResponseWriter, request *http.Request, trashed bool) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	account, ok := server.getActionAccount(writer, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	service, err := server.driveService(ctx, account)
	if err != nil {
		server.writeFileDriveError(writer, account, err)
		return
	}
	file, err := service.Files.Update(chi.URLParam(request, "fileId"), &drive.File{Trashed: trashed, ForceSendFields: []string{"Trashed"}}).Fields("id,name,mimeType,parents,size,modifiedTime,md5Checksum,webViewLink,trashed").Context(ctx).Do()
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	item, err := server.cacheAndSerializeDriveFile(ctx, account, file)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "File was updated but metadata could not be cached.")
		return
	}
	writeJSON(writer, http.StatusOK, item)
}

func (server *Server) streamDriveFile(writer http.ResponseWriter, request *http.Request) {
	account, ok := server.getActionAccount(writer, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 2*time.Hour)
	defer cancel()
	service, err := server.driveService(ctx, account)
	if err != nil {
		server.writeFileDriveError(writer, account, err)
		return
	}
	fileID := chi.URLParam(request, "fileId")
	metadata, err := service.Files.Get(fileID).Fields("id,name,mimeType,size,webViewLink").Context(ctx).Do()
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	googleNative := strings.HasPrefix(metadata.MimeType, "application/vnd.google-apps.")
	var response *http.Response
	if googleNative {
		response, err = service.Files.Export(fileID, "application/pdf").Context(ctx).Download()
	} else {
		get := service.Files.Get(fileID)
		if rangeHeader := request.Header.Get("Range"); rangeHeader != "" {
			get.Header().Set("Range", rangeHeader)
		}
		response, err = get.Context(ctx).Download()
	}
	if err != nil {
		server.writeFileDriveError(writer, account, classifyDriveAPIError(err))
		return
	}
	defer response.Body.Close()
	contentType := response.Header.Get("Content-Type")
	if contentType == "" && googleNative {
		contentType = "application/pdf"
	}
	if contentType == "" {
		contentType = metadata.MimeType
	}
	preview := request.URL.Query().Get("preview") == "true"
	if preview && !safePreviewType(contentType) {
		writeError(writer, http.StatusUnsupportedMediaType, "preview_unsupported", "This file type cannot be safely previewed. Download it to view it.")
		return
	}
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.Header().Set("Cache-Control", "private, no-store")
	writer.Header().Set("Accept-Ranges", response.Header.Get("Accept-Ranges"))
	if response.Header.Get("Content-Range") != "" {
		writer.Header().Set("Content-Range", response.Header.Get("Content-Range"))
	}
	if response.ContentLength >= 0 {
		writer.Header().Set("Content-Length", strconv.FormatInt(response.ContentLength, 10))
	}
	if preview {
		writer.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		writer.Header().Set("Content-Disposition", "inline; filename*=UTF-8''"+url.PathEscape(metadata.Name))
	} else {
		writer.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(metadata.Name))
	}
	writer.WriteHeader(response.StatusCode)
	_, _ = io.Copy(writer, response.Body)
}

func safePreviewType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return strings.HasPrefix(mediaType, "image/") && mediaType != "image/svg+xml" ||
		mediaType == "application/pdf" || mediaType == "text/plain" ||
		strings.HasPrefix(mediaType, "audio/") || strings.HasPrefix(mediaType, "video/")
}

func (server *Server) getActionAccount(writer http.ResponseWriter, request *http.Request) (dbqueries.DriveAccount, bool) {
	account, err := dbqueries.New(server.db).GetDriveAccount(request.Context(), chi.URLParam(request, "accountId"))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(writer, http.StatusNotFound, "not_found", "Google Drive account not found.")
		return dbqueries.DriveAccount{}, false
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to read the Google Drive account.")
		return dbqueries.DriveAccount{}, false
	}
	return account, true
}

func (server *Server) writeFileDriveError(writer http.ResponseWriter, account dbqueries.DriveAccount, err error) {
	warning, _ := server.mergedDriveWarning(context.Background(), account, err)
	status := http.StatusBadGateway
	if warning.Code == "drive_rate_limited" {
		status = http.StatusServiceUnavailable
	}
	writeError(writer, status, warning.Code, warning.AccountEmail+": "+warning.Message)
}
