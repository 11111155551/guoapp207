/// App 内代理的状态模型：订阅里的节点、延迟、当前选中项。
class ProxyAgentNode {
  const ProxyAgentNode({
    required this.id,
    required this.name,
    required this.type,
    required this.server,
    required this.port,
    required this.delay,
    required this.ok,
    required this.selected,
    required this.unsupported,
  });

  final String id;
  final String name;
  final String type;
  final String server;
  final int port;
  final int delay;
  final bool ok;
  final bool selected;
  final String unsupported;

  bool get supported => unsupported.isEmpty;

  factory ProxyAgentNode.fromJson(Map<String, dynamic> json) => ProxyAgentNode(
    id: json['id'] as String? ?? '',
    name: json['name'] as String? ?? '',
    type: json['type'] as String? ?? '',
    server: json['server'] as String? ?? '',
    port: (json['port'] as num?)?.toInt() ?? 0,
    delay: (json['delay'] as num?)?.toInt() ?? 0,
    ok: json['ok'] as bool? ?? false,
    selected: json['selected'] as bool? ?? false,
    unsupported: json['unsupported'] as String? ?? '',
  );
}

/// 一套可一键切换的组合（对应小火箭的「场景」）。
class ProxyScene {
  const ProxyScene({required this.name, required this.mode, required this.nodeId});

  final String name;
  final String mode;
  final String nodeId;

  factory ProxyScene.fromJson(Map<String, dynamic> json) => ProxyScene(
    name: json['name'] as String? ?? '',
    mode: json['mode'] as String? ?? 'rule',
    nodeId: json['nodeId'] as String? ?? '',
  );
}

class ProxyAgentState {
  const ProxyAgentState({
    required this.running,
    required this.enabled,
    required this.port,
    required this.subscriptionUrl,
    required this.subscriptionName,
    required this.updatedAt,
    required this.selectedId,
    required this.selectedName,
    required this.summary,
    required this.mode,
    required this.directRules,
    required this.proxyRules,
    required this.scenes,
    required this.nodes,
    required this.error,
    required this.logs,
  });

  const ProxyAgentState.empty()
    : running = false,
      enabled = false,
      port = 0,
      subscriptionUrl = '',
      subscriptionName = '',
      updatedAt = 0,
      selectedId = '',
      selectedName = '',
      summary = '',
      mode = 'rule',
      directRules = const [],
      proxyRules = const [],
      scenes = const [],
      nodes = const [],
      error = '',
      logs = const [];

  final bool running;
  final bool enabled;
  final int port;
  final String subscriptionUrl;
  final String subscriptionName;
  final int updatedAt;
  final String selectedId;
  final String selectedName;
  final String summary;
  final String mode;
  final List<String> directRules;
  final List<String> proxyRules;
  final List<ProxyScene> scenes;
  final List<ProxyAgentNode> nodes;
  final String error;
  final List<String> logs;

  int get usableCount => nodes.where((node) => node.ok).length;
  int get supportedCount => nodes.where((node) => node.supported).length;

  factory ProxyAgentState.fromJson(Map<String, dynamic> json) =>
      ProxyAgentState(
        running: json['running'] as bool? ?? false,
        enabled: json['enabled'] as bool? ?? false,
        port: (json['port'] as num?)?.toInt() ?? 0,
        subscriptionUrl: json['subscriptionUrl'] as String? ?? '',
        subscriptionName: json['subscriptionName'] as String? ?? '',
        updatedAt: (json['updatedAt'] as num?)?.toInt() ?? 0,
        selectedId: json['selectedId'] as String? ?? '',
        selectedName: json['selectedName'] as String? ?? '',
        summary: json['summary'] as String? ?? '',
        mode: json['mode'] as String? ?? 'rule',
        directRules: [
          for (final item in (json['directRules'] as List? ?? const []))
            if (item is String) item,
        ],
        proxyRules: [
          for (final item in (json['proxyRules'] as List? ?? const []))
            if (item is String) item,
        ],
        scenes: [
          for (final item in (json['scenes'] as List? ?? const []))
            if (item is Map<String, dynamic>) ProxyScene.fromJson(item),
        ],
        nodes: [
          for (final item in (json['nodes'] as List? ?? const []))
            if (item is Map<String, dynamic>) ProxyAgentNode.fromJson(item),
        ],
        error: json['error'] as String? ?? '',
        logs: [
          for (final item in (json['logs'] as List? ?? const []))
            if (item is String) item,
        ],
      );
}