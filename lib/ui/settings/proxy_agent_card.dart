import 'dart:async';

import 'package:flutter/material.dart';

import '../../app_language.dart';
import '../../core_bridge.dart';
import '../../proxy_agent.dart';
import '../app_scope.dart';
import '../widgets/focus_ring.dart';
import '../widgets/form_text_field.dart';
import '../widgets/group_card.dart';
import 'settings_rows.dart';

/// 网络设置里的「节点订阅」卡片：填小火箭订阅、选节点、一键测速、开关。
/// 代理内核跑在 App 进程内，开启后 App 内的站源/模块/播放请求都从节点出去，
/// 不接管系统流量（iOS 侧载包拿不到 Network Extension 权限）。
class ProxyAgentCard extends StatefulWidget {
  const ProxyAgentCard({super.key, required this.editable, required this.note});

  final bool editable;
  final String note;

  @override
  State<ProxyAgentCard> createState() => _ProxyAgentCardState();
}

class _ProxyAgentCardState extends State<ProxyAgentCard> {
  ProxyAgentState _state = const ProxyAgentState.empty();
  String _error = '';
  bool _busy = false;
  String _busyLabel = '';
  bool _expanded = false;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => _reload());
  }

  AppRepository get _repository => AppScope.of(context).repository;

  Future<void> _reload() async {
    if (!mounted) return;
    try {
      final state = await _repository.proxyAgentStatus();
      if (mounted) setState(() => _state = state);
    } catch (failure) {
      if (mounted) setState(() => _error = '$failure');
    }
  }

  Future<void> _run(
    Future<ProxyAgentState> Function(AppRepository repository) action, {
    String label = '',
  }) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _busyLabel = label;
      _error = '';
    });
    try {
      final state = await action(_repository);
      if (mounted) setState(() => _state = state);
    } catch (failure) {
      if (mounted) setState(() => _error = '$failure');
    } finally {
      if (mounted) {
        setState(() {
          _busy = false;
          _busyLabel = '';
        });
      }
    }
  }

  Future<void> _editSubscription() async {
    final address = await showDialog<String>(
      context: context,
      builder: (context) => _SubscriptionDialog(initial: _state.subscriptionUrl),
    );
    if (address == null || address.isEmpty || !mounted) return;
    await _run(
      (repository) => repository.proxyAgentImport(address),
      label: tr('正在导入订阅…'),
    );
  }

  Future<void> _toggle(bool enabled) async {
    await _run(
      (repository) => repository.proxyAgentEnable(enabled),
      label: enabled ? tr('正在启动代理…') : '',
    );
  }

  Map<String, String> get _modeOptions => {
    'rule': tr('配置 · 按规则分流'),
    'global': tr('代理 · 全部走节点'),
    'direct': tr('直连 · 全部不走'),
  };

  Future<void> _setMode(String? mode) async {
    if (mode == null || mode == _state.mode) return;
    await _run((repository) => repository.proxyAgentMode(mode));
  }

  Future<void> _editRules({required bool direct}) async {
    final values = await showDialog<List<String>>(
      context: context,
      builder: (context) => _RulesDialog(
        title: direct ? tr('直连规则') : tr('强制代理规则'),
        hint: direct ? 'example.cn' : 'example.com',
        helper: direct
            ? tr('每行一个域名后缀，命中的直接连，不走节点')
            : tr('每行一个域名后缀，命中的强制走节点，优先于直连规则'),
        initial: direct ? _state.directRules : _state.proxyRules,
      ),
    );
    if (values == null || !mounted) return;
    await _run(
      (repository) => repository.proxyAgentRules(
        direct: direct ? values : _state.directRules,
        proxy: direct ? _state.proxyRules : values,
      ),
    );
  }

  Future<void> _openScenes() async {
    final choice = await showDialog<String>(
      context: context,
      builder: (context) => _SceneDialog(
        title: tr('场景'),
        scenes: _state.scenes,
        modeLabel: (mode) => _modeOptions[mode] ?? mode,
        canSave: _state.nodes.isNotEmpty,
      ),
    );
    if (choice == null || !mounted) return;
    if (choice == 'save') {
      final name = await showDialog<String>(
        context: context,
        builder: (context) => _NameDialog(
          title: tr('保存为场景'),
          hint: tr('例如：家里 WiFi、出门 4G'),
        ),
      );
      if (name == null || name.isEmpty || !mounted) return;
      await _run((repository) => repository.proxyAgentSaveScene(name));
      return;
    }
    if (choice.startsWith('apply:')) {
      await _run(
        (repository) => repository.proxyAgentApplyScene(choice.substring(6)),
      );
      return;
    }
    if (choice.startsWith('delete:')) {
      await _run(
        (repository) => repository.proxyAgentDeleteScene(choice.substring(7)),
      );
    }
  }

  Future<void> _speedTest() async {
    await _run(
      (repository) => repository.proxyAgentSpeedTest(const []),
      label: tr('正在测速…'),
    );
  }

  Future<void> _select(ProxyAgentNode node) async {
    if (node.selected) return;
    await _run((repository) => repository.proxyAgentSelect(node.id));
  }

  String get _statusText {
    if (_busy && _busyLabel.isNotEmpty) return _busyLabel;
    if (_state.running) {
      final name = _state.selectedName.isEmpty ? tr('未选择节点') : _state.selectedName;
      return '${tr('已开启')} · 127.0.0.1:${_state.port} · $name';
    }
    if (_state.nodes.isEmpty) return tr('还没有导入订阅');
    return tr('已关闭，开启后 App 内请求走节点');
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final nodes = _state.nodes;
    return SettingsCard(
      children: [
        SwitchTile(
          title: tr('代理节点（App 内）'),
          subtitle: _statusText,
          value: _state.enabled,
          onChanged: widget.editable && !_busy ? _toggle : null,
        ),
        SettingsTile(
          title: tr('订阅地址'),
          subtitle: _state.summary.isEmpty
              ? tr('支持小火箭 / Clash 分享链接订阅，仅存本机')
              : '${_state.summary} · ${tr('更新于')} ${_formatTime(_state.updatedAt)}',
          value: _state.subscriptionUrl.isEmpty ? tr('未设置') : tr('已导入'),
          enabled: widget.editable && !_busy,
          onTap: widget.editable && !_busy ? _editSubscription : null,
        ),
        ValueTile<String>(
          title: tr('连接模式'),
          subtitle: switch (_state.mode) {
            'global' => tr('所有请求都从节点出去'),
            'direct' => tr('所有请求都直连，相当于停用代理'),
            _ => tr('局域网和常见国内站点直连，其余走节点'),
          },
          options: _modeOptions,
          value: _state.mode,
          onChanged: widget.editable && !_busy && _state.nodes.isNotEmpty
              ? _setMode
              : null,
        ),
        if (_state.mode == 'rule')
          SettingsTile(
            title: tr('直连规则'),
            subtitle: _state.directRules.isEmpty
                ? tr('补充要走直连的域名后缀')
                : _state.directRules.join('、'),
            value: '${_state.directRules.length}',
            enabled: widget.editable && !_busy,
            onTap: widget.editable && !_busy
                ? () => _editRules(direct: true)
                : null,
          ),
        if (_state.mode == 'rule')
          SettingsTile(
            title: tr('强制代理规则'),
            subtitle: _state.proxyRules.isEmpty
                ? tr('补充必须走节点的域名后缀')
                : _state.proxyRules.join('、'),
            value: '${_state.proxyRules.length}',
            enabled: widget.editable && !_busy,
            onTap: widget.editable && !_busy
                ? () => _editRules(direct: false)
                : null,
          ),
        SettingsTile(
          title: tr('场景'),
          subtitle: _state.scenes.isEmpty
              ? tr('把常用的节点和模式存成一套，一键切换')
              : _state.scenes.map((scene) => scene.name).join('、'),
          value: '${_state.scenes.length}',
          enabled: widget.editable && !_busy,
          onTap: widget.editable && !_busy ? _openScenes : null,
        ),
        if (nodes.isNotEmpty)
          SettingsTile(
            title: tr('节点'),
            subtitle: _state.supportedCount == 0
                ? tr('订阅里的协议暂不支持，换一个节点组试试')
                : tr('测速后点一下即可切换，开启时立即生效'),
            value:
                '${_state.usableCount}/${_state.supportedCount} ${tr('可用')}',
            onTap: () => setState(() => _expanded = !_expanded),
            trailing: Icon(
              _expanded
                  ? Icons.expand_less_rounded
                  : Icons.expand_more_rounded,
              color: theme.colorScheme.onSurfaceVariant,
            ),
          ),
        if (_expanded && nodes.isNotEmpty)
          ConstrainedBox(
            constraints: const BoxConstraints(maxHeight: 320),
            child: ListView.builder(
              shrinkWrap: true,
              padding: const EdgeInsets.symmetric(vertical: 4),
              itemCount: nodes.length,
              itemBuilder: (context, index) => _nodeRow(nodes[index]),
            ),
          ),
        if (nodes.isNotEmpty)
          SettingsTile(
            title: tr('一键测速'),
            subtitle: tr('逐个真实连通一次，显示毫秒数'),
            value: _busy ? _busyLabel : null,
            enabled: widget.editable && !_busy,
            onTap: widget.editable && !_busy ? _speedTest : null,
          ),
        if (nodes.isNotEmpty)
          SettingsTile(
            title: tr('清空节点与订阅'),
            enabled: widget.editable && !_busy,
            onTap: widget.editable && !_busy
                ? () => _run((repository) => repository.proxyAgentClear())
                : null,
          ),
        if (_error.isNotEmpty || _state.error.isNotEmpty)
          SettingsTile(
            title: tr('提示'),
            subtitle: _error.isNotEmpty ? _error : _state.error,
          ),
        SettingsTile(title: tr('说明'), subtitle: widget.note),
      ],
    );
  }

  Widget _nodeRow(ProxyAgentNode node) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final selected = node.id == _state.selectedId;
    return InkWell(
      onTap: node.supported && widget.editable && !_busy
          ? () => _select(node)
          : null,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 10),
        child: Row(
          children: [
            Icon(
              selected
                  ? Icons.radio_button_checked_rounded
                  : Icons.radio_button_off_rounded,
              size: 20,
              color: node.supported
                  ? colors.primary
                  : colors.onSurfaceVariant.withValues(alpha: 0.5),
            ),
            const SizedBox(width: 12),
            Expanded(
              child: Text(
                node.name,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: theme.textTheme.bodyMedium?.copyWith(
                  color: node.supported
                      ? colors.onSurface
                      : colors.onSurfaceVariant.withValues(alpha: 0.6),
                ),
              ),
            ),
            const SizedBox(width: 8),
            Text(
              _delayText(node),
              style: theme.textTheme.bodySmall?.copyWith(
                color: node.ok
                    ? colors.primary
                    : colors.onSurfaceVariant.withValues(alpha: 0.7),
              ),
            ),
          ],
        ),
      ),
    );
  }

  String _delayText(ProxyAgentNode node) {
    if (!node.supported) return node.unsupported;
    if (node.delay <= 0) return tr('未测');
    return '${node.delay} ms';
  }

  String _formatTime(int seconds) {
    if (seconds <= 0) return tr('未更新');
    final time = DateTime.fromMillisecondsSinceEpoch(seconds * 1000);
    String two(int value) => value.toString().padLeft(2, '0');
    return '${time.month}-${two(time.day)} ${two(time.hour)}:${two(time.minute)}';
  }
}

class _SubscriptionDialog extends StatefulWidget {
  const _SubscriptionDialog({required this.initial});

  final String initial;

  @override
  State<_SubscriptionDialog> createState() => _SubscriptionDialogState();
}

class _SubscriptionDialogState extends State<_SubscriptionDialog> {
  late final _address = TextEditingController(text: widget.initial);

  @override
  void dispose() {
    _address.dispose();
    super.dispose();
  }

  void _submit() {
    final address = _address.text.trim();
    if (address.isNotEmpty) Navigator.pop(context, address);
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text(tr('订阅地址')),
    content: SizedBox(
      width: 460,
      child: FormTextField(
        controller: _address,
        autofocus: true,
        url: true,
        onSubmitted: (_) => _submit(),
        decoration: InputDecoration(
          hintText: 'https://example.com/api/v1/client/subscribe?token=…',
          helperText: tr('把小火箭里那条订阅链接整条粘进来'),
        ),
      ),
    ),
    actions: [
      FocusRing(
        radius: 20,
        child: TextButton(
          onPressed: () => Navigator.pop(context),
          child: Text(tr('取消')),
        ),
      ),
      FocusRing(
        radius: 20,
        child: FilledButton(onPressed: _submit, child: Text(tr('导入'))),
      ),
    ],
  );
}
class _RulesDialog extends StatefulWidget {
  const _RulesDialog({
    required this.title,
    required this.hint,
    required this.helper,
    required this.initial,
  });

  final String title;
  final String hint;
  final String helper;
  final List<String> initial;

  @override
  State<_RulesDialog> createState() => _RulesDialogState();
}

class _RulesDialogState extends State<_RulesDialog> {
  late final _controller = TextEditingController(
    text: widget.initial.join('\n'),
  );

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  void _submit() {
    final values = [
      for (final line in _controller.text.split('\n'))
        if (line.trim().isNotEmpty) line.trim(),
    ];
    Navigator.pop(context, values);
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text(widget.title),
    content: SizedBox(
      width: 460,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        spacing: 10,
        children: [
          Text(
            widget.helper,
            style: Theme.of(context).textTheme.bodySmall,
          ),
          TextField(
            controller: _controller,
            minLines: 6,
            maxLines: 12,
            keyboardType: TextInputType.multiline,
            decoration: InputDecoration(
              border: const OutlineInputBorder(),
              hintText: widget.hint,
              alignLabelWithHint: true,
            ),
          ),
        ],
      ),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.pop(context),
        child: Text(tr('取消')),
      ),
      FilledButton(onPressed: _submit, child: Text(tr('保存'))),
    ],
  );
}

class _NameDialog extends StatefulWidget {
  const _NameDialog({required this.title, required this.hint});

  final String title;
  final String hint;

  @override
  State<_NameDialog> createState() => _NameDialogState();
}

class _NameDialogState extends State<_NameDialog> {
  final _controller = TextEditingController();

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  void _submit() {
    final name = _controller.text.trim();
    if (name.isNotEmpty) Navigator.pop(context, name);
  }

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text(widget.title),
    content: SizedBox(
      width: 360,
      child: TextField(
        controller: _controller,
        autofocus: true,
        onSubmitted: (_) => _submit(),
        decoration: InputDecoration(hintText: widget.hint),
      ),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.pop(context),
        child: Text(tr('取消')),
      ),
      FilledButton(onPressed: _submit, child: Text(tr('保存'))),
    ],
  );
}

class _SceneDialog extends StatelessWidget {
  const _SceneDialog({
    required this.title,
    required this.scenes,
    required this.modeLabel,
    required this.canSave,
  });

  final String title;
  final List<ProxyScene> scenes;
  final String Function(String mode) modeLabel;
  final bool canSave;

  @override
  Widget build(BuildContext context) => AlertDialog(
    title: Text(title),
    content: SizedBox(
      width: 420,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        spacing: 6,
        children: [
          if (scenes.isEmpty)
            Padding(
              padding: const EdgeInsets.symmetric(vertical: 12),
              child: Text(
                tr('还没有场景。调好节点和模式后存一套，下次一点就回来。'),
                style: Theme.of(context).textTheme.bodySmall,
              ),
            ),
          for (final scene in scenes)
            ListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(scene.name),
              subtitle: Text(modeLabel(scene.mode)),
              onTap: () => Navigator.pop(context, 'apply:${scene.name}'),
              trailing: IconButton(
                tooltip: tr('删除'),
                icon: const Icon(Icons.delete_outline_rounded),
                onPressed: () => Navigator.pop(context, 'delete:${scene.name}'),
              ),
            ),
        ],
      ),
    ),
    actions: [
      TextButton(
        onPressed: () => Navigator.pop(context),
        child: Text(tr('关闭')),
      ),
      FilledButton(
        onPressed: canSave ? () => Navigator.pop(context, 'save') : null,
        child: Text(tr('保存当前为场景')),
      ),
    ],
  );
}
