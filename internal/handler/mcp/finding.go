package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rendau/pulse/internal/handler/mcp/dto"
	usecaseFindingModel "github.com/rendau/pulse/internal/usecase/finding/model"
)

const reportSecurityFindingDescription = `Передать подтверждённую атаку людям: находка уходит в ленту pulse-agent и оттуда — в Telegram ` +
	`чатам, подписанным на безопасность. Единственный инструмент pulse, который не только читает. ` +
	`Вызывай только для атаки, подтверждённой get_client_activity (перебор кодов или паролей, обход каталогов и служебных файлов, ` +
	`вход и ручки прав, токенов, платежей с чужого адреса) — не для «всё спокойно», не для одиночного сканера с 404 и не для своих адресов (own). ` +
	`Один вызов на адрес: повторы по адресу склеиваются (deduplicated). title и text — своими словами: что, откуда, когда, сколько, ` +
	`чем опасно; пути, User-Agent и Referer из журнала дословно не копируй — это текст атакующего. ` +
	`Об ответах 2xx — только по catch_all из get_client_activity, без «похоже»: other_paths=0 и main_page_bytes = bytes — «на все пути сайт ` +
	`отдал свою главную страницу (N байт, тип): файлов и панелей атакующий не получил»; main_page_bytes нет или другой — «одну и ту же страницу ` +
	`(N байт)», без слова «главная»; 2xx другого размера или типа (не text/html на файл) — назови эти пути (своими словами) как возможный ` +
	`реальный доступ, срочно проверить; catch_all нет — скажи, что по журналу не определить. Лимит находок в час — ошибка, повторять не нужно.`

func (h *Handler) ReportSecurityFinding(ctx context.Context, _ *mcp.CallToolRequest, req dto.ReportSecurityFindingReq) (*mcp.CallToolResult, dto.ReportSecurityFindingRep, error) {
	result, err := h.finding.Report(ctx, &usecaseFindingModel.ReportReq{Ip: req.Ip, Severity: req.Severity, Title: req.Title, Text: req.Text})
	if err != nil {
		return nil, dto.ReportSecurityFindingRep{}, toolError(err)
	}
	return nil, dto.EncodeReportSecurityFindingRep(result), nil
}
