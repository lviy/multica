# 工作室

Multica `workspace_page` 插件。安装并启用后，左侧导航会出现「工作室」；页面用 2.5D 像素房间展示当前工作区的运行中任务、工作中的 Agent 和参与过任务的 Agent。

## 功能

- 每个有 `running` 任务的 Issue 对应一个房间，显示任务编号、标题、运行人数和运行时长。
- 工作中的 Agent 坐在电脑工位前；排队中和参与中的 Agent 位于协作休息区。
- 默认只显示运行中房间，可切换为包含 `queued` / `dispatched` 任务。
- 每 3 秒刷新；页面隐藏时暂停，回到可见状态立即刷新。也可手动刷新或切换紧凑布局。
- 点击「打开任务 ↗」通过宿主受限的 `ui.navigate` 跳转到 Issue。
- Agent 头像按「工作区自定义覆盖 → 内置 Gemini 精灵 → 按 Agent ID 生成的确定性像素小人」取值。`emoji:` 头像会显示为角色徽章。
- 点击 Agent 可查看详情、上传本地图片并像素化为 64×64 PNG，或恢复默认形象。图片只在沙箱内用 Canvas 处理，不上传到外部服务。
- 无运行中任务时显示像素休息室空态。

## 权限

| Scope | 用途 |
| --- | --- |
| `tasks:read` | 读取当前用户可见的运行中与排队中任务 |
| `issues:read` | 读取任务对应的 Issue 摘要和参与 Agent ID |
| `agents:read` | 读取当前用户可见 Agent 的名字和头像 |
| `storage:workspace` | 在当前工作区保存 `pixel-avatars-v1` 自定义头像 |

所有数据均通过 Multica Plugin Bridge 获取，访问控制由宿主执行。头像存储在写入前检查序列化结果必须小于 90 KB，为单 key 的 100 KB 上限留出余量。

## 目录

- `multica.plugin.json`：插件清单和 `studio` surface 声明。
- `ui/main.js`：零运行时依赖的经典脚本，包含 Bridge、轮询、房间 UI、像素头像和本地图片处理，不需要构建。
- `ui/main.test.mjs`：基于 `node:test` 与 `node:vm` 的测试。
- `scripts/generate-avatars.mjs`：维护者使用的 Gemini 精灵生成脚本，不会被打包页面的代码加载。

在仓库根目录运行：

```bash
node --test "plugins/pixel-studio/**/*.test.mjs"
```

## 生成或补充内置 Agent 精灵

脚本读取开发机环境变量 `GEMINI_API_KEY`，调用 Gemini 图片生成 API，再用最近邻缩放生成 64×64 PNG Data URI，最后只更新 `ui/main.js` 中这两个标记之间的对象：

```js
/* __BUILTIN_PIXEL_AVATARS_START__ */
const BUILTIN_PIXEL_AVATARS = {};
/* __BUILTIN_PIXEL_AVATARS_END__ */
```

脚本需要开发机临时安装 `sharp`，插件本身不依赖它：

```bash
npm install --no-save --package-lock=false sharp
```

准备一个 `agents.json`，内容可以是数组，也可以是 `{ "agents": [...] }`：

```json
{
  "agents": [
    {
      "id": "agent-uuid",
      "name": "兔兔",
      "avatar_url": "https://example.com/avatar.webp"
    },
    {
      "id": "agent-uuid-2",
      "name": "岛村",
      "avatar_path": "./local-avatar.png"
    },
    {
      "id": "agent-uuid-3",
      "name": "小火",
      "avatar_url": "emoji:🔥"
    }
  ]
}
```

运行：

```bash
export GEMINI_API_KEY="..."
node plugins/pixel-studio/scripts/generate-avatars.mjs \
  --agents ./agents.json \
  --model gemini-2.5-flash-image
```

默认保留已有精灵，只为缺少内置头像的 Agent 生成。常用参数：

- `--entry <path>`：指定另一个插件入口，默认是当前插件的 `ui/main.js`。
- `--only <id,id>`：只处理指定 Agent。
- `--force`：连同已有精灵一起重新生成。
- `--asset-base <url>`：为相对 `avatar_url` 提供地址前缀。
- `--timeout-ms <ms>`：设置每次下载或生成请求的超时时间。

API Key 只存在当前开发机环境中，不要写入 `agents.json`、插件源码或 zip。脚本每成功生成一个头像就写回一次，后续请求失败不会丢掉本次已保存的结果。不要把临时安装的 `node_modules` 打进插件包。

## 打包与安装

清单和 `ui/main.js` 必须位于 zip 包根目录。在仓库根目录执行：

```bash
cd plugins/pixel-studio
zip -r ../../pixel-studio.zip . \
  -x "ui/*.test.mjs" "node_modules/*"
```

然后在 **Settings → Plugins** 上传 zip、安装并启用。Web 与 Desktop 都使用同一个 `workspace_page` surface。

本地开发也可以把 `MULTICA_PLUGIN_DIR` 指向 `plugins/pixel-studio/`，由 Multica 从磁盘发布。`ui/main.js` 不能加入顶层 `import`、`export`、`await` 或 `import.meta`，否则发布时的 `ParseBundle` 校验会拒绝它。
