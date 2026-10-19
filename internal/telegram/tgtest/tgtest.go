// Package tgtest — фейковый сервер Telegram Bot API для тестов.
// Принимает запросы клиента api.Client, запоминает их и раздаёт апдейты из очереди.
package tgtest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EvgFil26/segbot/internal/telegram/api"
)

// Call — один запрос бота к API.
type Call struct {
	Method   string
	Params   map[string]string // поля JSON или multipart (кроме файла)
	FileName string            // имя файла для sendPhoto/sendDocument
	File     []byte
}

// Server — фейковый Bot API.
type Server struct {
	*httptest.Server

	mu      sync.Mutex
	updates []api.Update
	nextUpd int64
	nextMsg int64
	calls   []Call
	files   map[string][]byte // file_id → содержимое
	// FailNext: метод → код ошибки, которую вернуть один раз (например, 429).
	FailNext map[string]int
}

// New запускает сервер. Закрыть: srv.Close().
func New() *Server {
	s := &Server{files: map[string][]byte{}, nextMsg: 1000, FailNext: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

// AddFile регистрирует файл, который бот сможет скачать по file_id.
func (s *Server) AddFile(fileID string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[fileID] = data
}

// Push ставит апдейт в очередь getUpdates.
func (s *Server) Push(u api.Update) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextUpd++
	u.UpdateID = s.nextUpd
	s.updates = append(s.updates, u)
}

// Calls возвращает копию журнала запросов (кроме getUpdates).
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// CallsOf возвращает запросы одного метода.
func (s *Server) CallsOf(method string) []Call {
	var out []Call
	for _, c := range s.Calls() {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// WaitFor ждёт, пока число вызовов метода станет не меньше n.
func (s *Server) WaitFor(method string, n int, timeout time.Duration) []Call {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c := s.CallsOf(method); len(c) >= n {
			return c
		}
		time.Sleep(10 * time.Millisecond)
	}
	return s.CallsOf(method)
}

// Texts — тексты всех sendMessage и editMessageText по порядку.
func (s *Server) Texts() []string {
	var out []string
	for _, c := range s.Calls() {
		if c.Method == "sendMessage" || c.Method == "editMessageText" {
			out = append(out, c.Params["text"])
		}
	}
	return out
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	if strings.HasPrefix(path, "file/") {
		parts := strings.SplitN(path, "/", 3) // file, bot<token>, <file_path>
		s.mu.Lock()
		data, ok := s.files[strings.TrimPrefix(parts[len(parts)-1], "files/")]
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
		return
	}
	method := path[strings.LastIndex(path, "/")+1:]
	call := Call{Method: method, Params: map[string]string{}}

	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		_ = r.ParseMultipartForm(32 << 20)
		for k, v := range r.MultipartForm.Value {
			call.Params[k] = v[0]
		}
		for _, fhs := range r.MultipartForm.File {
			f, _ := fhs[0].Open()
			call.File, _ = io.ReadAll(f)
			call.FileName = fhs[0].Filename
			_ = f.Close()
		}
	} else {
		var raw map[string]json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&raw)
		for k, v := range raw {
			var str string
			if json.Unmarshal(v, &str) == nil {
				call.Params[k] = str
			} else {
				call.Params[k] = string(v)
			}
		}
	}

	s.mu.Lock()
	if code, ok := s.FailNext[method]; ok {
		delete(s.FailNext, method)
		s.mu.Unlock()
		writeErr(w, code)
		return
	}
	if method != "getUpdates" {
		s.calls = append(s.calls, call)
	}
	s.mu.Unlock()

	switch method {
	case "getUpdates":
		s.getUpdates(w, call)
	case "getMe":
		writeOK(w, api.User{ID: 1, IsBot: true, FirstName: "SegBot", Username: "segbot_test_bot"})
	case "sendMessage", "sendPhoto", "sendDocument":
		s.mu.Lock()
		s.nextMsg++
		id := s.nextMsg
		s.mu.Unlock()
		chatID, _ := strconv.ParseInt(call.Params["chat_id"], 10, 64)
		writeOK(w, api.Message{MessageID: id, Chat: api.Chat{ID: chatID, Type: "private"}})
	case "getFile":
		id := call.Params["file_id"]
		s.mu.Lock()
		data, ok := s.files[id]
		s.mu.Unlock()
		if !ok {
			writeErr(w, http.StatusBadRequest)
			return
		}
		writeOK(w, api.File{FileID: id, FileSize: int64(len(data)), FilePath: "files/" + id})
	default: // editMessageText, deleteMessage, answerCallbackQuery, setMyCommands
		writeOK(w, true)
	}
}

func (s *Server) getUpdates(w http.ResponseWriter, call Call) {
	offset, _ := strconv.ParseInt(call.Params["offset"], 10, 64)
	timeout, _ := strconv.Atoi(call.Params["timeout"])
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		s.mu.Lock()
		var out []api.Update
		for _, u := range s.updates {
			if u.UpdateID >= offset {
				out = append(out, u)
			}
		}
		s.mu.Unlock()
		if len(out) > 0 || time.Now().After(deadline) {
			writeOK(w, out)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func writeOK(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

func writeErr(w http.ResponseWriter, code int) {
	w.Header().Set("Content-Type", "application/json")
	resp := map[string]any{"ok": false, "error_code": code, "description": http.StatusText(code)}
	if code == http.StatusTooManyRequests {
		resp["parameters"] = map[string]int{"retry_after": 1}
	}
	_ = json.NewEncoder(w).Encode(resp)
}
