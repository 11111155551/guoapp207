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