package publish

import "net/http"

func (p *Service) chooseFiles(w http.ResponseWriter, r *http.Request) {
	var request struct{ Multiple bool }
	if !payload(w, r, &request) {
		return
	}
	p.choosePaths(w, "云桥lite · 选择发布文件", false, request.Multiple)
}

func (p *Service) chooseDirectory(w http.ResponseWriter, _ *http.Request) {
	p.choosePaths(w, "云桥lite · 选择本机目录", true, false)
}

func (p *Service) choosePaths(w http.ResponseWriter, title string, folder, multiple bool) {
	if !p.pickerMu.TryLock() {
		problem(w, http.StatusConflict, "文件选择窗口已打开，请在该窗口中完成选择。")
		return
	}
	defer p.pickerMu.Unlock()
	paths, err := chooseNativePaths(title, folder, multiple)
	if err != nil {
		problem(w, http.StatusInternalServerError, "无法打开或读取 文件选择窗口。")
		return
	}
	respond(w, http.StatusOK, paths)
}
