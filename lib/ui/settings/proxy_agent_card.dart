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