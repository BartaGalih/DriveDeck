package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"drivedeck/backend/internal/database/dbqueries"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
)

const maxTransferBytes int64 = 10 << 30

var errTemporaryPermissionCleanup = errors.New("temporary Drive permission could not be removed")

func (server *Server) startTransferWorkers(count int) {
	for range count {
		server.workerGroup.Add(1)
		go server.transferWorker()
	}
}

func (server *Server) transferWorker() {
	defer server.workerGroup.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		server.processNextTransfer()
		select {
		case <-server.workerCtx.Done():
			return
		case <-server.transferWake:
		case <-ticker.C:
		}
	}
}

func (server *Server) processNextTransfer() {
	queries := dbqueries.New(server.db)
	jobs, err := queries.ListPendingTransferJobs(server.workerCtx, 50)
	if err != nil {
		return
	}
	for _, job := range jobs {
		claimed, err := queries.ClaimTransferJob(server.workerCtx, job.ID)
		if err != nil || claimed != 1 {
			continue
		}
		ctx, cancel := context.WithTimeout(server.workerCtx, 2*time.Hour)
		err = server.executeTransfer(ctx, job)
		cancel()
		if err != nil {
			message := transferSafeError(err)
			_ = queries.FailTransferJob(context.WithoutCancel(server.workerCtx), dbqueries.FailTransferJobParams{ErrorMessage: sql.NullString{String: message, Valid: true}, ID: job.ID})
		}
		return
	}
}

func (server *Server) createTransferJob(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	var input struct {
		SourceAccountID      string `json:"sourceAccountId"`
		DestinationAccountID string `json:"destinationAccountId"`
		SourceFileID         string `json:"sourceFileId"`
		Operation            string `json:"operation"`
		ConfirmNativeMove    bool   `json:"confirmNativeMove"`
	}
	if !decodeJSON(writer, request, &input) {
		return
	}
	if input.SourceAccountID == "" || input.DestinationAccountID == "" || input.SourceFileID == "" || input.SourceAccountID == input.DestinationAccountID || (input.Operation != "copy" && input.Operation != "move") {
		writeError(writer, http.StatusBadRequest, "invalid_transfer", "Choose a file, two different connected accounts, and copy or move.")
		return
	}
	queries := dbqueries.New(server.db)
	sourceAccount, err := queries.GetDriveAccount(request.Context(), input.SourceAccountID)
	if err != nil {
		writeError(writer, http.StatusNotFound, "not_found", "Source Google Drive account not found.")
		return
	}
	destinationAccount, err := queries.GetDriveAccount(request.Context(), input.DestinationAccountID)
	if err != nil {
		writeError(writer, http.StatusNotFound, "not_found", "Destination Google Drive account not found.")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	service, err := server.driveService(ctx, sourceAccount)
	if err != nil {
		server.writeFileDriveError(writer, sourceAccount, err)
		return
	}
	file, err := service.Files.Get(input.SourceFileID).Fields("id,name,mimeType,size,md5Checksum,trashed").Context(ctx).Do()
	if err != nil {
		server.writeFileDriveError(writer, sourceAccount, classifyDriveAPIError(err))
		return
	}
	if file.Trashed {
		writeError(writer, http.StatusBadRequest, "invalid_transfer", "Trashed files cannot be transferred.")
		return
	}
	if file.MimeType == "application/vnd.google-apps.folder" {
		writeError(writer, http.StatusBadRequest, "folder_transfer_unsupported", "Folder transfers are not supported.")
		return
	}
	isNative := strings.HasPrefix(file.MimeType, "application/vnd.google-apps.")
	if input.Operation == "move" && isNative && !input.ConfirmNativeMove {
		writeError(writer, http.StatusBadRequest, "native_move_confirmation_required", "Confirm that the original Google-native file should be moved to trash after verification.")
		return
	}
	jobID := uuid.NewString()
	var totalBytes sql.NullInt64
	if file.Size > 0 {
		totalBytes = sql.NullInt64{Int64: file.Size, Valid: true}
	}
	confirmNativeMove := int64(0)
	if input.ConfirmNativeMove {
		confirmNativeMove = 1
	}
	if err := queries.CreateTransferJob(request.Context(), dbqueries.CreateTransferJobParams{
		ID: jobID, SourceAccountID: sourceAccount.ID, DestinationAccountID: destinationAccount.ID,
		SourceFileID: file.Id, Operation: input.Operation, TotalBytes: totalBytes,
		ConfirmNativeMove: confirmNativeMove, SourceFileName: file.Name,
	}); err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to create transfer job.")
		return
	}
	select {
	case server.transferWake <- struct{}{}:
	default:
	}
	job, err := queries.GetTransferJob(request.Context(), jobID)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Transfer was queued but its status could not be read.")
		return
	}
	writeJSON(writer, http.StatusAccepted, serializeTransferJob(job))
}

func (server *Server) listTransferJobs(writer http.ResponseWriter, request *http.Request) {
	jobs, err := dbqueries.New(server.db).ListTransferJobs(request.Context(), 100)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to list transfer jobs.")
		return
	}
	response := make([]map[string]any, 0, len(jobs))
	for _, job := range jobs {
		response = append(response, serializeTransferJob(job))
	}
	writeJSON(writer, http.StatusOK, map[string]any{"jobs": response})
}

func (server *Server) retryTransferJob(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	queries := dbqueries.New(server.db)
	id := chi.URLParam(request, "jobId")
	updated, err := queries.RetryTransferJob(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to retry transfer job.")
		return
	}
	if updated != 1 {
		writeError(writer, http.StatusConflict, "transfer_not_retryable", "Only failed transfer jobs can be retried.")
		return
	}
	job, err := queries.GetTransferJob(request.Context(), id)
	if err != nil {
		writeError(writer, http.StatusNotFound, "not_found", "Transfer job not found.")
		return
	}
	select {
	case server.transferWake <- struct{}{}:
	default:
	}
	writeJSON(writer, http.StatusAccepted, serializeTransferJob(job))
}

func (server *Server) deleteTransferJob(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	deleted, err := dbqueries.New(server.db).DeleteFinishedTransferJob(request.Context(), chi.URLParam(request, "jobId"))
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to remove transfer from the tray.")
		return
	}
	if deleted != 1 {
		writeError(writer, http.StatusConflict, "transfer_not_removable", "Only finished or failed transfers can be removed.")
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func serializeTransferJob(job dbqueries.TransferJob) map[string]any {
	result := map[string]any{
		"id": job.ID, "sourceAccountId": job.SourceAccountID, "destinationAccountId": job.DestinationAccountID,
		"sourceFileId": job.SourceFileID, "sourceFileName": job.SourceFileName, "operation": job.Operation, "state": job.State,
		"retryCount": job.RetryCount, "createdAt": job.CreatedAt, "updatedAt": job.UpdatedAt,
	}
	if job.DestinationFileID.Valid {
		result["destinationFileId"] = job.DestinationFileID.String
	}
	if job.ErrorMessage.Valid {
		result["errorMessage"] = job.ErrorMessage.String
	}
	if job.ProgressBytes.Valid {
		result["progressBytes"] = job.ProgressBytes.Int64
	}
	if job.TotalBytes.Valid {
		result["totalBytes"] = job.TotalBytes.Int64
	}
	return result
}

func (server *Server) executeTransfer(ctx context.Context, job dbqueries.TransferJob) error {
	queries := dbqueries.New(server.db)
	sourceAccount, err := queries.GetDriveAccount(ctx, job.SourceAccountID)
	if err != nil {
		return errors.New("source account is no longer connected")
	}
	destinationAccount, err := queries.GetDriveAccount(ctx, job.DestinationAccountID)
	if err != nil {
		return errors.New("destination account is no longer connected")
	}
	sourceService, err := server.driveService(ctx, sourceAccount)
	if err != nil {
		return err
	}
	destinationService, err := server.driveService(ctx, destinationAccount)
	if err != nil {
		return err
	}
	sourceFile, err := sourceService.Files.Get(job.SourceFileID).Fields("id,name,mimeType,size,md5Checksum,trashed").Context(ctx).Do()
	if err != nil {
		return classifyDriveAPIError(err)
	}
	if sourceFile.Trashed || sourceFile.MimeType == "application/vnd.google-apps.folder" {
		return errors.New("source file is unavailable or is a folder")
	}
	if sourceFile.Size > maxTransferBytes {
		return errors.New("file exceeds the 10 GiB transfer limit")
	}
	if strings.HasPrefix(sourceFile.MimeType, "application/vnd.google-apps.") && job.Operation == "move" && job.ConfirmNativeMove == 0 {
		return errors.New("Google-native move confirmation is required")
	}
	if job.TemporaryPermissionID.Valid {
		if err := removeTemporaryTransferPermission(ctx, sourceService, sourceFile.Id, job.TemporaryPermissionID.String); err != nil {
			return errTemporaryPermissionCleanup
		}
		if err := queries.ClearTransferPermissionID(ctx, job.ID); err != nil {
			return err
		}
	}
	copyFile, err := server.findTransferCopy(ctx, destinationService, job.ID)
	if err != nil {
		return classifyDriveAPIError(err)
	}
	if copyFile == nil {
		copyFile, err = server.copyWithTemporaryPermission(ctx, sourceService, destinationService, sourceFile, destinationAccount.Email, job.ID)
		if err != nil {
			if copyFile != nil || errors.Is(err, errTemporaryPermissionCleanup) {
				return err
			}
			copyFile, err = server.findTransferCopy(ctx, destinationService, job.ID)
			if err == nil && copyFile == nil {
				copyFile, err = server.streamTransferFallback(ctx, sourceService, destinationService, sourceFile, job.ID, job.ID)
			}
			if err != nil {
				return classifyDriveAPIError(err)
			}
		}
	}
	verified, err := destinationService.Files.Get(copyFile.Id).Fields("id,name,mimeType,size,md5Checksum").Context(ctx).Do()
	if err != nil {
		return classifyDriveAPIError(err)
	}
	if err := verifyTransferFile(sourceFile, verified); err != nil {
		return err
	}
	if job.Operation == "move" {
		_, err := sourceService.Files.Update(sourceFile.Id, &drive.File{Trashed: true}).Fields("id,trashed").Context(ctx).Do()
		if err != nil {
			return classifyDriveAPIError(err)
		}
	}
	return queries.CompleteTransferJob(ctx, dbqueries.CompleteTransferJobParams{
		DestinationFileID: sql.NullString{String: verified.Id, Valid: true}, ID: job.ID,
	})
}

func (server *Server) copyWithTemporaryPermission(ctx context.Context, sourceService, destinationService *drive.Service, sourceFile *drive.File, destinationEmail, jobID string) (copied *drive.File, err error) {
	permission, err := sourceService.Permissions.Create(sourceFile.Id, &drive.Permission{Type: "user", Role: "reader", EmailAddress: destinationEmail}).SendNotificationEmail(false).Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	queries := dbqueries.New(server.db)
	if err := queries.SetTransferPermissionID(ctx, dbqueries.SetTransferPermissionIDParams{TemporaryPermissionID: sql.NullString{String: permission.Id, Valid: true}, ID: jobID}); err != nil {
		if cleanupErr := removeTemporaryTransferPermission(ctx, sourceService, sourceFile.Id, permission.Id); cleanupErr != nil {
			return nil, errTemporaryPermissionCleanup
		}
		return nil, err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if cleanupErr := removeTemporaryTransferPermission(cleanupCtx, sourceService, sourceFile.Id, permission.Id); cleanupErr != nil {
			err = errTemporaryPermissionCleanup
			return
		}
		if cleanupErr := queries.ClearTransferPermissionID(context.WithoutCancel(cleanupCtx), jobID); cleanupErr != nil {
			err = cleanupErr
		}
	}()
	copied, err = destinationService.Files.Copy(sourceFile.Id, transferCopyMetadata(sourceFile, jobID)).Fields("id,name,mimeType,size,md5Checksum").Context(ctx).Do()
	return copied, err
}

func removeTemporaryTransferPermission(ctx context.Context, service *drive.Service, fileID, permissionID string) error {
	err := service.Permissions.Delete(fileID, permissionID).Context(ctx).Do()
	if err == nil {
		return nil
	}
	var apiError *googleapi.Error
	if errors.As(err, &apiError) && apiError.Code == http.StatusNotFound {
		return nil
	}
	return err
}

func transferCopyMetadata(sourceFile *drive.File, jobID string) *drive.File {
	return &drive.File{Name: sourceFile.Name, MimeType: sourceFile.MimeType, AppProperties: map[string]string{"drivedeckJob": jobID}}
}

func (server *Server) findTransferCopy(ctx context.Context, service *drive.Service, jobID string) (*drive.File, error) {
	query := fmt.Sprintf("appProperties has { key='drivedeckJob' and value='%s' } and trashed = false", jobID)
	files, err := service.Files.List().Q(query).PageSize(2).Fields("files(id,name,mimeType,size,md5Checksum)").Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	if len(files.Files) == 0 {
		return nil, nil
	}
	if len(files.Files) > 1 {
		return nil, errors.New("multiple destination copies exist for this transfer")
	}
	return files.Files[0], nil
}

func (server *Server) streamTransferFallback(ctx context.Context, sourceService, destinationService *drive.Service, sourceFile *drive.File, jobID, transferID string) (*drive.File, error) {
	response, err := sourceService.Files.Get(sourceFile.Id).Context(ctx).Download()
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	temporary, err := os.CreateTemp("", "drivedeck-transfer-*")
	if err != nil {
		return nil, errors.New("unable to stage transfer on disk")
	}
	path := temporary.Name()
	defer os.Remove(path)
	defer temporary.Close()
	progress := &transferProgressWriter{writer: temporary, update: func(total int64) {
		_ = dbqueries.New(server.db).UpdateTransferJobProgress(context.WithoutCancel(ctx), dbqueries.UpdateTransferJobProgressParams{ProgressBytes: sql.NullInt64{Int64: total, Valid: true}, ID: transferID})
	}}
	bytesCopied, err := io.Copy(progress, io.LimitReader(response.Body, maxTransferBytes+1))
	if err != nil {
		return nil, errors.New("unable to download source file for transfer")
	}
	if bytesCopied > maxTransferBytes {
		return nil, errors.New("file exceeds the 10 GiB transfer limit")
	}
	if _, err := temporary.Seek(0, io.SeekStart); err != nil {
		return nil, errors.New("unable to stage transfer on disk")
	}
	created, err := destinationService.Files.Create(transferCopyMetadata(sourceFile, jobID)).Media(temporary, googleapi.ContentType(sourceFile.MimeType)).Fields("id,name,mimeType,size,md5Checksum").Context(ctx).Do()
	if err != nil {
		return nil, err
	}
	return created, nil
}

type transferProgressWriter struct {
	writer io.Writer
	bytes  int64
	update func(int64)
}

func (writer *transferProgressWriter) Write(data []byte) (int, error) {
	count, err := writer.writer.Write(data)
	writer.bytes += int64(count)
	if writer.update != nil && writer.bytes%(8<<20) < int64(count) {
		writer.update(writer.bytes)
	}
	return count, err
}

func verifyTransferFile(source, destination *drive.File) error {
	if destination.Id == "" || source.Name != destination.Name || source.MimeType != destination.MimeType {
		return errors.New("copied file metadata did not match the source")
	}
	if !strings.HasPrefix(source.MimeType, "application/vnd.google-apps.") {
		if source.Size > 0 && destination.Size > 0 && destination.Size != source.Size {
			return errors.New("copied file size did not match the source")
		}
		if source.Md5Checksum != "" && destination.Md5Checksum != source.Md5Checksum {
			return errors.New("copied file checksum did not match the source")
		}
	}
	return nil
}

func transferSafeError(err error) string {
	switch {
	case errors.Is(err, errDriveReconnect):
		return "A Google account needs to reconnect before this transfer can continue."
	case errors.Is(err, errDriveRateLimited):
		return "Google Drive temporarily rate limited this transfer. Retry later."
	case errors.Is(err, errDriveAPIDisabled):
		return "Google Drive API is unavailable for one of the connected accounts."
	case errors.Is(err, errDriveCredential):
		return "A saved Google Drive credential is unavailable. Reconnect the account."
	default:
		message := err.Error()
		if strings.Contains(message, "token") || strings.Contains(message, "credential") || strings.Contains(message, "authorization") {
			return "Google Drive could not complete this transfer. Check the account connection and retry."
		}
		return message
	}
}
