# 便签

Multica `sidebar_panel` 便签插件，支持多张私人便签、清单勾选、自动保存和宿主主题跟随。只申请 `storage:user` 权限，数据保存在当前用户的 `sticky-notes-v1` 存储项中。

## 目录

- `multica.plugin.json`：插件清单与 surface 声明。
- `ui/main.js`：零依赖经典脚本，包含界面、Bridge 客户端和存储逻辑，不需要构建。
- `ui/main.test.mjs`：基于 `node:test` 与 `node:vm` 的单测。

在仓库根目录运行：

```bash
node --test "plugins/sticky-note/**/*.test.mjs"
```

## 发布

将整个 `plugins/sticky-note/` 目录打成 zip（清单及 `ui/main.js` 必须位于包根目录），然后在 **Settings → Plugins** 上传并安装。

本地开发也可以把 `MULTICA_PLUGIN_DIR` 指向插件目录，由 Multica 从磁盘发布；无需安装 npm 依赖或启动插件服务。`ui/main.js` 不能加入顶层 `import`、`export`、`await` 或 `import.meta`，否则发布时的 bundle 校验会拒绝它。
