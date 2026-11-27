package publish

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

const (
	maxUploadFileGiB         = 20
	maxUploadFileBytes int64 = maxUploadFileGiB << 30
)

type Network struct{ Address func() string }

type Service struct {
	store    *store
	dir      string
	network  Network
	index    indexes
	renderer renderer
	guest    access
	receive  receiveRuntime
	mutation sync.Mutex
	dropMu   sync.Mutex
	pickerMu sync.Mutex
}

func Open(dir string, network Network) (*Service, error) {
	return OpenWithTokenProtection(dir, network, platformTokens())
}

func OpenWithTokenProtection(dir string, network Network, tokens TokenProtection) (*Service, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	s, err := openStore(dir, tokens)
	if err != nil {
		return nil, err
	}
	p := &Service{store: s, dir: dir, network: network, index: indexes{wake: make(chan struct{}, 1)}}
	p.guest.sessions = map[string]guestSession{}
	p.guest.attempts = map[string]attemptWindow{}
	p.renderer.dir = filepath.Join(dir, "previews")
	p.renderer.slot = make(chan struct{}, 1)
	p.receive.init()
	return p, nil
}

func (p *Service) Close() error {
	p.renderer.close()
	return p.store.db.Close()
}

func (p *Service) RegisterLocal(mux *http.ServeMux) {
	p.registerReceivers(mux)
	mux.HandleFunc("POST /api/local/filesystem/choose-files", p.chooseFiles)
	mux.HandleFunc("POST /api/local/filesystem/choose-directory", p.chooseDirectory)
	mux.HandleFunc("GET /api/local/spaces", p.listSpaces)
	mux.HandleFunc("POST /api/local/spaces", p.createSpace)
	mux.HandleFunc("PATCH /api/local/spaces/{space}", p.updateSpace)
	mux.HandleFunc("DELETE /api/local/spaces/{space}", p.deleteSpace)
	mux.HandleFunc("POST /api/local/spaces/{space}/{action}", p.spaceAction)
	mux.HandleFunc("GET /api/local/spaces/{space}/nodes", p.localNodes)
	mux.HandleFunc("POST /api/local/spaces/{space}/nodes", p.createNode)
	mux.HandleFunc("POST /api/local/spaces/{space}/nodes/import", p.importDroppedFile)
	mux.HandleFunc("PATCH /api/local/spaces/{space}/nodes/{node}", p.updateNode)
	mux.HandleFunc("DELETE /api/local/spaces/{space}/nodes/{node}", p.deleteNode)
	mux.HandleFunc("GET /api/local/spaces/{space}/nodes/{node}/download", p.original(p.localFile))
	mux.HandleFunc("GET /api/local/spaces/{space}/nodes/{node}/preview", p.preview(p.localFile))
	mux.HandleFunc("GET /api/local/spaces/{space}/nodes/{node}/preview/{page}", p.preview(p.localFile))
}

func respond(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func problem(w http.ResponseWriter, status int, message string) {
	respond(w, status, struct {
		Message   string `json:"message"`
		RequestID string `json:"requestId"`
	}{message, rand.Text()})
}

func failed(w http.ResponseWriter, err error) {
	var receiving *receiveError
	if errors.As(err, &receiving) {
		problem(w, receiving.status, receiving.message)
		return
	}
	switch {
	case errors.Is(err, errInvalid), errors.Is(err, errEmpty):
		problem(w, 400, err.Error())
	case errors.Is(err, errConflict):
		problem(w, 409, errConflict.Error())
	case errors.Is(err, errMissing):
		problem(w, 404, "找不到此项目。")
	case errors.Is(err, errTokenProtection):
		problem(w, 503, errTokenProtection.Error())
	case errors.Is(err, errSource):
		problem(w, 503, errSource.Error())
	default:
		problem(w, 500, "本机服务暂时无法完成操作。")
	}
}

func payload(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF {
		failed(w, errInvalid)
		return false
	}
	return true
}

type spaceInput struct {
	Name        string
	Description string
}

func (input *spaceInput) valid() bool {
	input.Name = strings.TrimSpace(input.Name)
	return goodName(input.Name) && len([]rune(input.Description)) <= 2000
}

func goodName(name string) bool {
	return name != "" && name != "." && name != ".." && len([]rune(name)) <= 255 &&
		!strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (p *Service) listSpaces(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	spaces, err := p.store.spaces(ctx)
	if err != nil {
		failed(w, err)
		return
	}
	url := p.network.Address()
	for i := range spaces {
		item := &spaces[i]
		item.Status = "stopped"
		if !item.Running {
			continue
		}
		item.Status = "offline"
		if url == "" {
			continue
		}
		token, err := p.store.tokens.recover(item.encrypted)
		if err != nil {
			item.Status = "link-unavailable"
			continue
		}
		item.ShareURL = url + "/s/" + string(token)
		item.Status = "running"
		nodes, err := p.store.queryNodes(ctx, "WHERE space=? AND kind!='folder'", item.ID)
		if err != nil {
			failed(w, err)
			return
		}
		for _, n := range nodes {
			if p.unavailable(n) {
				item.Status = "partial"
				break
			}
		}
	}
	respond(w, 200, spaces)
}

func (p *Service) createSpace(w http.ResponseWriter, r *http.Request) {
	var input spaceInput
	if !payload(w, r, &input) {
		return
	}
	if !input.valid() {
		failed(w, errInvalid)
		return
	}
	item, err := p.store.createSpace(r.Context(), input.Name, input.Description)
	if err != nil {
		failed(w, err)
		return
	}
	respond(w, 201, item)
}

func (p *Service) updateSpace(w http.ResponseWriter, r *http.Request) {
	var input spaceInput
	if !payload(w, r, &input) {
		return
	}
	if !input.valid() {
		failed(w, errInvalid)
		return
	}
	err := requireChange(p.store.db.ExecContext(r.Context(), "UPDATE spaces SET name=?,description=? WHERE id=?", input.Name, input.Description, r.PathValue("space")))
	if err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(204)
}

func (p *Service) deleteSpace(w http.ResponseWriter, r *http.Request) {
	p.mutation.Lock()
	defer p.mutation.Unlock()
	id := r.PathValue("space")
	err := requireChange(p.store.db.ExecContext(r.Context(), "DELETE FROM spaces WHERE id=?", id))
	if err != nil {
		failed(w, err)
		return
	}
	p.guest.revoke(id)
	p.index.notify()
	w.WriteHeader(204)
}

func (p *Service) spaceAction(w http.ResponseWriter, r *http.Request) {
	p.mutation.Lock()
	defer p.mutation.Unlock()
	ctx, id := r.Context(), r.PathValue("space")
	if _, err := p.store.getSpace(ctx, id); err != nil {
		failed(w, err)
		return
	}
	var err error
	switch r.PathValue("action") {
	case "start":
		if p.network.Address() == "" {
			problem(w, 409, "访客服务尚未就绪，请检查本机服务状态。")
			return
		}
		err = p.store.setRunning(ctx, id, true)
	case "stop":
		err = p.store.setRunning(ctx, id, false)
	case "reset-link":
		var hash, secret []byte
		hash, secret, err = p.store.newToken()
		if err == nil {
			_, err = p.store.db.ExecContext(ctx, "UPDATE spaces SET token_hash=?,token_secret=?,version=version+1 WHERE id=?", hash, secret, id)
		}
	case "password":
		var input struct{ Password string }
		if !payload(w, r, &input) {
			return
		}
		if len(input.Password) > 256 {
			failed(w, errInvalid)
			return
		}
		var digest []byte
		if input.Password != "" {
			digest, err = hashPassword(input.Password)
		}
		if err == nil {
			_, err = p.store.db.ExecContext(ctx, "UPDATE spaces SET password=?,version=version+1 WHERE id=?", digest, id)
		}
	default:
		failed(w, errMissing)
		return
	}
	if err != nil {
		failed(w, err)
		return
	}
	if r.PathValue("action") != "start" {
		p.guest.revoke(id)
	}
	w.WriteHeader(204)
}

type nodeInput struct {
	Kind        string
	Parent      *string
	Name        *string
	Source      *string
	Permissions *int
}

func (p *Service) createNode(w http.ResponseWriter, r *http.Request) {
	p.mutation.Lock()
	defer p.mutation.Unlock()
	var input nodeInput
	if !payload(w, r, &input) {
		return
	}
	ctx, sid := r.Context(), r.PathValue("space")
	if _, err := p.store.getSpace(ctx, sid); err != nil {
		failed(w, err)
		return
	}
	item := node{ID: rand.Text(), Space: sid, Kind: input.Kind, Permissions: allPermissions}
	switch input.Kind {
	case "folder":
		if input.Source != nil {
			failed(w, errInvalid)
			return
		}
	case "file", "mount":
		if input.Source == nil {
			failed(w, errInvalid)
			return
		}
		if err := p.selectSource(&item, *input.Source); err != nil {
			failed(w, err)
			return
		}
		item.Name = filepath.Base(item.Source)
		if item.Name == "\\" {
			item.Name = strings.TrimSuffix(item.Source, "\\")
		}
	default:
		failed(w, errInvalid)
		return
	}
	if err := applyNodeInput(&item, input); err != nil {
		failed(w, err)
		return
	}
	if item.Kind == "mount" {
		if err := p.validateMount(ctx, item.Anchor); err != nil {
			failed(w, err)
			return
		}
	}
	if err := p.store.saveNode(ctx, item, true); err != nil {
		failed(w, err)
		return
	}
	p.index.notify()
	respond(w, 201, item)
}

func applyNodeInput(item *node, input nodeInput) error {
	if input.Name != nil {
		item.Name = strings.TrimSpace(*input.Name)
	}
	if input.Parent != nil {
		item.Parent = *input.Parent
	}
	if !goodName(item.Name) {
		return errInvalid
	}
	if input.Permissions != nil {
		if item.Kind != "file" || *input.Permissions < 0 || *input.Permissions > allPermissions {
			return errInvalid
		}
		item.Permissions = *input.Permissions
	}
	return nil
}

func (p *Service) updateNode(w http.ResponseWriter, r *http.Request) {
	p.mutation.Lock()
	defer p.mutation.Unlock()
	var input nodeInput
	if !payload(w, r, &input) {
		return
	}
	ctx, sid, id := r.Context(), r.PathValue("space"), r.PathValue("node")
	if input.Kind != "" {
		failed(w, errInvalid)
		return
	}
	item, err := p.resolve(ctx, sid, id)
	if err != nil {
		failed(w, err)
		return
	}
	if item.mount != "" {
		if input.Name != nil || input.Source != nil || input.Parent != nil || input.Permissions == nil ||
			item.Kind != "file" || *input.Permissions < 0 || *input.Permissions > allPermissions {
			failed(w, errInvalid)
			return
		}
		f, _, _, err := p.openNode(item)
		if err != nil {
			failed(w, err)
			return
		}
		f.Close()
		err = p.store.setRule(ctx, item, *input.Permissions)
	} else {
		if err = applyNodeInput(&item, input); err == nil && input.Source != nil {
			if item.Kind == "folder" {
				err = errInvalid
			} else {
				err = p.selectSource(&item, *input.Source)
			}
		}
		if err == nil {
			if input.Source != nil && item.Kind == "mount" {
				err = p.validateMount(ctx, item.Anchor)
			}
		}
		if err == nil {
			err = p.store.saveNode(ctx, item, false)
		}
	}
	if err != nil {
		failed(w, err)
		return
	}
	p.index.notify()
	w.WriteHeader(204)
}

func (p *Service) deleteNode(w http.ResponseWriter, r *http.Request) {
	p.mutation.Lock()
	defer p.mutation.Unlock()
	err := p.store.removeNode(r.Context(), r.PathValue("space"), r.PathValue("node"))
	if err != nil {
		failed(w, err)
		return
	}
	p.index.notify()
	w.WriteHeader(204)
}

func (p *Service) resolve(ctx context.Context, sid, id string) (node, error) {
	if !strings.HasPrefix(id, "m-") {
		return p.store.getNode(ctx, sid, id)
	}
	item, ok := p.index.find(id)
	if !ok || item.Space != sid {
		return node{}, errMissing
	}
	mount, err := p.store.getNode(ctx, sid, item.mount)
	if err != nil || mount.RootKey != item.RootKey || mount.Anchor != item.Anchor {
		return node{}, errMissing
	}
	if item.Kind == "file" {
		rules, err := p.store.mappingRules(ctx, item.mount)
		if err != nil {
			return node{}, err
		}
		item.Permissions = rules.apply(item)
	}
	return item, nil
}

func (p *Service) unavailable(item node) bool {
	switch item.Kind {
	case "file":
		f, _, _, err := p.openNode(item)
		if err != nil {
			return true
		}
		f.Close()
	case "mount":
		current := p.index.get(item)
		if current == nil || current.partial {
			return true
		}
		root, _, err := verifiedRoot(item.Anchor, item.RootKey)
		if err != nil {
			return true
		}
		root.Close()
	}
	return false
}

type listing struct {
	Items      []node `json:"items"`
	Trail      []node `json:"trail"`
	TotalFiles int    `json:"totalFiles"`
	Cover      *node  `json:"cover,omitempty"`
}

func (p *Service) browse(ctx context.Context, sid, parent, query string, owner bool) (listing, error) {
	view := listing{Items: []node{}, Trail: []node{}}
	var container node
	var err error
	for id := parent; id != ""; {
		n, err := p.resolve(ctx, sid, id)
		if err != nil || n.Kind == "file" {
			return view, errMissing
		}
		if id == parent {
			container = n
		}
		view.Trail = append(view.Trail, n)
		id = n.Parent
	}
	for left, right := 0, len(view.Trail)-1; left < right; left, right = left+1, right-1 {
		view.Trail[left], view.Trail[right] = view.Trail[right], view.Trail[left]
	}
	var nodes []node
	if container.Kind == "mount" || container.Kind == "mapped-folder" {
		mount := container
		if container.mount != "" {
			mount, err = p.store.getNode(ctx, sid, container.mount)
			if err != nil {
				return view, err
			}
		}
		root, _, err := verifiedRoot(mount.Anchor, mount.RootKey)
		if err != nil {
			return view, err
		}
		root.Close()
		if container.Kind == "mapped-folder" {
			f, _, _, err := p.openNode(container)
			if err != nil {
				return view, err
			}
			f.Close()
		}
		current := p.index.get(mount)
		if current == nil {
			return view, errSource
		}
		nodes = append(nodes, current.children[parent]...)
		rules, err := p.store.mappingRules(ctx, mount.ID)
		if err != nil {
			return view, err
		}
		for i := range nodes {
			if nodes[i].Kind == "file" {
				nodes[i].Permissions = rules.apply(nodes[i])
			}
		}
	} else {
		nodes, err = p.store.queryNodes(ctx, "WHERE space=? AND COALESCE(parent,'')=?", sid, parent)
		if err != nil {
			return view, err
		}
	}
	summary, err := p.summarizeFiles(ctx, sid, owner)
	if err != nil {
		return view, err
	}
	view.TotalFiles = summary.total
	if summary.cover.ID != "" {
		file, info, _, err := p.openNode(summary.cover)
		if err == nil {
			describe(&summary.cover, info)
			cover := publicNode(summary.cover)
			view.Cover = &cover
			file.Close()
		}
	}
	query = strings.ToLower(strings.TrimSpace(query))
	for _, item := range nodes {
		if !owner && item.Kind == "file" && item.Permissions&visible == 0 {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(item.Name), query) {
			continue
		}
		if item.Kind == "file" {
			f, info, _, err := p.openNode(item)
			if err != nil {
				if !owner {
					continue
				}
				item.Unavailable = true
			} else {
				describe(&item, info)
				f.Close()
			}
		} else if item.Kind == "mount" {
			item.Unavailable = p.unavailable(item)
		} else if item.Kind == "mapped-folder" && !owner {
			f, _, _, err := p.openNode(item)
			if err != nil {
				continue
			}
			f.Close()
		}
		if owner {
			item.Dropped = p.isDropped(item)
		} else {
			item = publicNode(item)
		}
		if item.Kind != "file" {
			count := summary.children[item.ID]
			item.ChildCount = &count
		}
		view.Items = append(view.Items, item)
	}
	if !owner {
		for i := range view.Trail {
			view.Trail[i] = publicNode(view.Trail[i])
		}
	}
	return view, nil
}

type fileSummary struct {
	total    int
	children map[string]int
	cover    node
}

func (summary *fileSummary) add(item node, owner bool) {
	if item.Kind == "file" {
		if !owner && item.Permissions&visible == 0 {
			return
		}
		summary.total++
		format := item.Format
		if format == "" {
			format = previewFormat(item.Source)
		}
		if !owner && item.Permissions&preview != 0 && format != "" && format != "pdf" &&
			(summary.cover.ID == "" || item.ID < summary.cover.ID) {
			summary.cover = item
		}
	}
	summary.children[item.Parent]++
}

func (p *Service) summarizeFiles(ctx context.Context, sid string, owner bool) (fileSummary, error) {
	summary := fileSummary{children: map[string]int{}}
	nodes, err := p.store.queryNodes(ctx, "WHERE space=?", sid)
	if err != nil {
		return summary, err
	}
	for _, item := range nodes {
		summary.add(item, owner)
		if item.Kind != "mount" {
			continue
		}
		current := p.index.get(item)
		if current == nil {
			continue
		}
		var rules rules
		if !owner {
			rules, err = p.store.mappingRules(ctx, item.ID)
			if err != nil {
				return summary, err
			}
		}
		for _, entry := range current.byID {
			if !owner && entry.Kind == "file" {
				entry.Permissions = rules.apply(entry)
			}
			summary.add(entry, owner)
		}
	}
	return summary, nil
}

func publicNode(item node) node {
	item.Source, item.Anchor, item.Space, item.RootKey = "", "", "", ""
	return item
}

func (p *Service) localNodes(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), r.PathValue("space")
	if _, err := p.store.getSpace(ctx, id); err != nil {
		failed(w, err)
		return
	}
	if r.URL.Query().Get("folders") == "1" {
		list, err := p.store.queryNodes(ctx, "WHERE space=? AND kind='folder'", id)
		if err != nil {
			failed(w, err)
			return
		}
		respond(w, 200, list)
		return
	}
	view, err := p.browse(ctx, id, r.URL.Query().Get("parent"), r.URL.Query().Get("q"), true)
	if err != nil {
		failed(w, err)
		return
	}
	respond(w, 200, view)
}
