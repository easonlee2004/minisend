每次完成代码修改后，都要提交一次 git commit

## 新版 Go 核心客户端接入

- 每次对话开始处理本项工作时，先运行 `git status -sb`，确认当前分支为 `feature/frontend-core-integration`。
- 如果分支不符，先检查工作区。工作区干净时切换到目标分支并复查。遇到其他未提交改动时，保护原有工作，避免将其带入本分支。
- 每次提交前再次运行 `git branch --show-current`。只有当前分支为 `feature/frontend-core-integration` 时才可提交本项工作，禁止提交到 `main`。
