package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"time"
)

func (e *Engine) Send(ctx context.Context, target string, files []Source) (err error) {
	return e.SendTask(ctx, id(), target, "", files)
}

// SendTask pins the selected peer before sending even the file list.
func (e *Engine) SendTask(ctx context.Context, task, target, pin string, files []Source) (err error) {
	emit := func(v Event) { v.TaskID = task; v.Direction = "send"; e.emit(v) }
	if len(files) == 0 {
		return errors.New("no files")
	}
	req := offer{Info: e.self, Files: make(map[string]File)}
	files = append([]Source(nil), files...)
	for i := range files {
		files[i].ID = id()
		req.Files[files[i].ID] = files[i].File
	}
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if len(data) > maxMeta {
		return errors.New("file list too large")
	}
	c := e.client(pin)
	defer c.CloseIdleConnections()
	var g grant
	emit(Event{Kind: "waiting", Peer: target, Count: len(files)})
	if err = call(ctx, c, target, "prepare-upload", bytes.NewReader(data), -1, &g); err != nil {
		return err
	}
	if len(g.Tokens) == 0 {
		emit(Event{Kind: "skipped", Count: len(files)})
		return nil
	}
	if g.ID == "" {
		return errors.New("missing session ID")
	}
	defer func() {
		if err != nil {
			cancelCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_ = call(cancelCtx, c, target, "cancel?sessionId="+url.QueryEscape(g.ID), nil, -1, nil)
			emit(Event{Kind: "cancelled"})
		}
	}()
	m := &meter{e: e, task: task, direction: "send", start: time.Now()}
	for k, t := range g.Tokens {
		f, ok := req.Files[k]
		if !ok || t == "" {
			return errors.New("invalid file grant")
		}
		m.total += f.Size
	}
	emit(Event{Kind: "granted", Count: len(g.Tokens), Total: m.total})
	for _, f := range files {
		token, ok := g.Tokens[f.ID]
		if !ok {
			continue
		}
		emit(Event{Kind: "sending", Name: f.Name})
		src, openErr := f.Open()
		if openErr != nil {
			return openErr
		}
		q := url.Values{"sessionId": {g.ID}, "fileId": {f.ID}, "token": {token}}
		err = call(ctx, c, target, "upload?"+q.Encode(), io.TeeReader(io.LimitReader(src, f.Size), m), f.Size, nil)
		src.Close()
		if err != nil {
			return err
		}
		if f.OnSent != nil {
			f.OnSent()
		}
	}
	emit(Event{Kind: "completed", Count: len(g.Tokens)})
	return nil
}
