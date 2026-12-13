import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:media_kit/media_kit.dart';
import 'package:media_kit_video/media_kit_video.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'app_language.dart';
import 'bantang_live.dart';
import 'models.dart';

/// 直播主控页：只管“有哪些源”，点进去才是房间墙。
///
/// 之前的做法是把两个写死的源直接铺成平台切换条，一进页面就是别人的频道墙，
/// 既看不出自己有哪些源，也没法加。现在这里是一张源清单：
/// 内置源 + 自己添的源，可增删，可单独试连。
const String _ua =
    'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) '
    'AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1';

const String _sourceKindCatalog = 'catalog';
const String _sourceKindDirect = 'direct';
const String _sourceKindBantang = 'bantang';
const String _bantangUrl = 'bantang://live';
const String _bantangRoomPrefix = 'bantang://';

/// 首次启动写入的内置源。用户删掉就不会再加回来。
const List<Map<String, String>> _builtinSources = [
  {
    'name': '秀场线路 A',
    'url': 'http://api.hclyz.com:81/mf/',
    'kind': _sourceKindCatalog,
  },
  {
    'name': '秀场线路 B',
    'url': 'http://api.vipmisss.com:81/xcdsw/',
    'kind': _sourceKindCatalog,
  },
];

Future<dynamic> _getJson(String url) async {
  final client = HttpClient()
    ..connectionTimeout = const Duration(seconds: 8)
    ..idleTimeout = const Duration(seconds: 12);
  try {
    final request = await client.getUrl(Uri.parse(url));
    request.headers.set(HttpHeaders.userAgentHeader, _ua);
    final response = await request.close().timeout(const Duration(seconds: 12));
    if (response.statusCode < 200 || response.statusCode >= 300) return null;
    final body = await response.transform(utf8.decoder).join().timeout(
      const Duration(seconds: 15),
    );
    if (body.trim().isEmpty) return null;
    return jsonDecode(body);
  } catch (_) {
    return null;
  } finally {
    client.close(force: true);
  }
}

/// 把用户填的地址规整成可直接拼频道文件的形态。
String _normalizeCatalogUrl(String raw) {
  var url = raw.trim();
  if (url.isEmpty) return url;
  if (!url.startsWith('http://') && !url.startsWith('https://')) {
    url = 'http://$url';
  }
  if (!url.endsWith('/')) url = '$url/';
  return url;
}

class LiveSource {
  const LiveSource({
    required this.id,
    required this.name,
    required this.url,
    required this.kind,
    this.builtin = false,
  });

  final String id;
  final String name;
  final String url;
  final String kind;
  final bool builtin;

  bool get isDirect => kind == _sourceKindDirect;

  bool get isBantang => kind == _sourceKindBantang;

  String get kindLabel {
    if (isBantang) return tr('半糖');
    return isDirect ? tr('直链') : tr('清单');
  }

  Map<String, dynamic> toJson() => {
    'id': id,
    'name': name,
    'url': url,
    'kind': kind,
    'builtin': builtin,
  };

  static LiveSource? fromJson(Object? raw) {
    if (raw is! Map) return null;
    final url = '${raw['url'] ?? ''}'.trim();
    if (url.isEmpty) return null;
    final kind = '${raw['kind'] ?? _sourceKindCatalog}'.trim();
    return LiveSource(
      id: '${raw['id'] ?? url}',
      name: '${raw['name'] ?? ''}'.trim().isEmpty
          ? url
          : '${raw['name']}'.trim(),
      url: url,
      kind: kind == _sourceKindDirect
          ? _sourceKindDirect
          : (kind == _sourceKindBantang
                ? _sourceKindBantang
                : _sourceKindCatalog),
      builtin: raw['builtin'] == true,
    );
  }
}

abstract final class LiveSourceStore {
  static const _key = 'liveSources.v1';
  static const _seededKey = 'liveSources.seeded.v1';

  static Future<List<LiveSource>> load() async {
    final preferences = await SharedPreferences.getInstance();
    var sources = <LiveSource>[];
    final raw = preferences.getString(_key);
    var parsedOk = false;
    if (raw != null) {
      try {
        final decoded = jsonDecode(raw);
        if (decoded is List) {
          parsedOk = true;
          sources = [
            for (final item in decoded)
              if (LiveSource.fromJson(item) case final source?) source,
          ];
        }
      } catch (_) {}
    }
    if (!parsedOk && preferences.getBool(_seededKey) != true) {
      sources = [
        for (var index = 0; index < _builtinSources.length; index++)
          LiveSource(
            id: 'builtin-$index',
            name: _builtinSources[index]['name']!,
            url: _builtinSources[index]['url']!,
            kind: _builtinSources[index]['kind']!,
            builtin: true,
          ),
      ];
      await preferences.setBool(_seededKey, true);
      await save(sources);
    }
    // 早前版本把半糖写成了内置源，这里清掉：现在由用户自己添加。
    if (sources.any((source) => source.id == 'builtin-bantang')) {
      sources = sources
          .where((source) => source.id != 'builtin-bantang')
          .toList();
      await save(sources);
    }
    return sources;
  }

  static Future<void> save(List<LiveSource> sources) async {
    final preferences = await SharedPreferences.getInstance();
    await preferences.setString(
      _key,
      jsonEncode([for (final source in sources) source.toJson()]),
    );
  }
}

/// 主播/频道一条。
class LiveChannel {
  const LiveChannel({
    required this.title,
    required this.url,
    required this.image,
  });

  final String title;
  final String url;
  final String image;
}

/// 清单里的一级分组（平台/线路）。
class LiveGroup {
  const LiveGroup({
    required this.title,
    required this.address,
    required this.count,
  });

  final String title;
  final String address;
  final String count;
}

/// 解析清单 json：一级 `pingtai`，二级 `zhubo`/`list`，地址本身就是播放地址。
({List<LiveGroup> groups, List<LiveChannel> channels}) _parseCatalog(
  dynamic json,
) {
  final groups = <LiveGroup>[];
  final channels = <LiveChannel>[];
  if (json is! Map) return (groups: groups, channels: channels);
  final rawGroups = json['pingtai'];
  if (rawGroups is List) {
    for (final item in rawGroups) {
      if (item is! Map) continue;
      final title = '${item['title'] ?? ''}'.trim();
      final address = '${item['address'] ?? ''}'.trim();
      if (title.isEmpty || address.isEmpty) continue;
      groups.add(
        LiveGroup(
          title: title,
          address: address,
          count: '${item['Number'] ?? ''}',
        ),
      );
    }
  }
  final rawChannels = json['zhubo'] ?? json['list'];
  if (rawChannels is List) {
    for (final item in rawChannels) {
      if (item is! Map) continue;
      final url = '${item['address'] ?? ''}'.trim();
      if (url.isEmpty) continue;
      final title = '${item['title'] ?? ''}'.trim();
      channels.add(
        LiveChannel(
          title: title.isEmpty ? tr('未命名') : title,
          url: url,
          image: '${item['img'] ?? ''}'.trim(),
        ),
      );
    }
  }
  return (groups: groups, channels: channels);
}

/// 直播主控：源清单 + 添加/删除/试连。
class LivePage extends StatefulWidget {
  const LivePage({super.key, this.onOpenSite});

  /// 点「已装的直播站源」时交给上层：切到那个站源并回到浏览页。
  final Future<void> Function(String siteId)? onOpenSite;

  @override
  State<LivePage> createState() => _LivePageState();
}

class _LivePageState extends State<LivePage> {
  List<LiveSource> _sources = const [];
  final Map<String, String> _status = {};
  var _loading = true;

  @override
  void initState() {
    super.initState();
    _reload();
  }

  Future<void> _reload() async {
    final sources = await LiveSourceStore.load();
    if (!mounted) return;
    setState(() {
      _sources = sources;
      _loading = false;
    });
    for (final source in sources) {
      if (source.isDirect || source.isBantang) continue;
      unawaited(_probe(source));
    }
  }

  Future<void> _probe(LiveSource source) async {
    if (source.isBantang) return;
    final watch = Stopwatch()..start();
    final json = await _getJson('${_normalizeCatalogUrl(source.url)}json.txt');
    watch.stop();
    if (!mounted) return;
    if (json == null) {
      setState(() => _status[source.id] = tr('连不上'));
      return;
    }
    final ms = watch.elapsedMilliseconds;
    final parsed = _parseCatalog(json);
    setState(() {
      final base = parsed.groups.isEmpty
          ? (parsed.channels.isEmpty
                ? tr('没有可播的频道')
                : tr('{0} 个频道', ['${parsed.channels.length}']))
          : tr('{0} 个分组', ['${parsed.groups.length}']);
      _status[source.id] = '$base · $ms ms';
    });
  }

  Future<void> _speedTestAll() async {
    final targets = _sources.where((s) => !s.isDirect && !s.isBantang).toList();
    if (targets.isEmpty) return;
    setState(() {
      for (final source in targets) {
        _status[source.id] = tr('测速中…');
      }
    });
    await Future.wait(targets.map(_probe));
  }

  Future<void> _add() async {
    final result = await showModalBottomSheet<LiveSource>(
      context: context,
      isScrollControlled: true,
      showDragHandle: true,
      builder: (_) => const _AddSourceSheet(),
    );
    if (result == null || !mounted) return;
    final next = [..._sources, result];
    await LiveSourceStore.save(next);
    if (!mounted) return;
    setState(() => _sources = next);
    if (!result.isDirect && !result.isBantang) await _probe(result);
  }

  Future<void> _remove(LiveSource source) async {
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (dialogContext) => AlertDialog(
        title: Text(tr('删除这个源？')),
        content: Text(source.name),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(dialogContext).pop(false),
            child: Text(tr('取消')),
          ),
          FilledButton(
            onPressed: () => Navigator.of(dialogContext).pop(true),
            child: Text(tr('删除')),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    final next = [
      for (final item in _sources)
        if (item.id != source.id) item,
    ];
    await LiveSourceStore.save(next);
    if (!mounted) return;
    setState(() {
      _sources = next;
      _status.remove(source.id);
    });
  }

  Future<void> _open(LiveSource source) async {
    if (source.isDirect) {
      await Navigator.of(context).push(
        MaterialPageRoute<void>(
          builder: (_) => LivePlayerPage(title: source.name, url: source.url),
        ),
      );
      return;
    }
    await Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => LiveChannelsPage(source: source),
      ),
    );
    if (mounted) await _probe(source);
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: Text(tr('直播')),
        actions: [
          IconButton(
            onPressed: _speedTestAll,
            icon: const Icon(Icons.speed_rounded),
            tooltip: tr('全部测速'),
          ),
          IconButton(
            onPressed: _add,
            icon: const Icon(Icons.add_rounded),
            tooltip: tr('添加直播源'),
          ),
        ],
      ),
      body: _loading
          ? const Center(child: CircularProgressIndicator())
          : _sources.isEmpty
          ? _empty()
          : RefreshIndicator(
              onRefresh: _reload,
              child: ListView(
                padding: const EdgeInsets.fromLTRB(12, 8, 12, 28),
                children: [
                  Padding(
                    padding: const EdgeInsets.fromLTRB(4, 0, 4, 10),
                    child: Text(
                      tr('点源进频道，⚡ 全部测速，+ 加自己的源'),
                      style: Theme.of(context).textTheme.bodySmall,
                    ),
                  ),
                  for (final source in _sources) _card(source),
                  if (_liveSites.isNotEmpty) ...[
                    const SizedBox(height: 10),
                    Padding(
                      padding: const EdgeInsets.fromLTRB(4, 0, 4, 8),
                      child: Text(
                        tr('已装的直播站源'),
                        style: Theme.of(context).textTheme.titleSmall,
                      ),
                    ),
                    for (final site in _liveSites) _siteCard(site),
                    Padding(
                      padding: const EdgeInsets.fromLTRB(4, 2, 4, 10),
                      child: Text(
                        tr('这些是模块自带的站源，点一下会切到它并在浏览页打开。'),
                        style: Theme.of(context).textTheme.bodySmall,
                      ),
                    ),
                  ],
                  const SizedBox(height: 8),
                  OutlinedButton.icon(
                    onPressed: _add,
                    icon: const Icon(Icons.add_rounded),
                    label: Text(tr('添加直播源')),
                  ),
                ],
              ),
            ),
    );
  }

  Widget _empty() {
    return Center(
      child: Padding(
        padding: const EdgeInsets.all(28),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            const Icon(Icons.live_tv_outlined, size: 44),
            const SizedBox(height: 14),
            Text(
              tr('还没有直播源'),
              style: Theme.of(context).textTheme.titleMedium,
            ),
            const SizedBox(height: 8),
            Text(
              tr('支持两种：一是频道清单地址（形如 http://xxx/mf/ 的 json 目录），'
                  '二是 flv / m3u8 直链。'),
              textAlign: TextAlign.center,
              style: Theme.of(context).textTheme.bodySmall,
            ),
            const SizedBox(height: 18),
            FilledButton.icon(
              onPressed: _add,
              icon: const Icon(Icons.add_rounded),
              label: Text(tr('添加直播源')),
            ),
          ],
        ),
      ),
    );
  }

  /// 已装站源里名字/描述带直播字样的，多半就是秀场类模块。
  List<SourceSite> get _liveSites {
    final result = <SourceSite>[];
    for (final site in SourceSite.values) {
      final text = '${site.name}${site.description}'.toLowerCase();
      if (text.contains('直播') ||
          text.contains('秀场') ||
          text.contains('live')) {
        result.add(site);
      }
    }
    return result;
  }

  Widget _siteCard(SourceSite site) {
    return Card(
      clipBehavior: Clip.antiAlias,
      margin: const EdgeInsets.only(bottom: 10),
      child: ListTile(
        leading: const CircleAvatar(
          child: Icon(Icons.extension_rounded, size: 20),
        ),
        title: Text(site.name, maxLines: 1, overflow: TextOverflow.ellipsis),
        subtitle: Text(
          site.description.isEmpty ? tr('模块站源') : site.description,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: Theme.of(context).textTheme.bodySmall,
        ),
        trailing: const Icon(Icons.chevron_right_rounded, size: 20),
        onTap: () {
          final open = widget.onOpenSite;
          if (open != null) unawaited(open(site.id));
        },
      ),
    );
  }

  Widget _card(LiveSource source) {
    final status = _status[source.id];
    return Card(
      clipBehavior: Clip.antiAlias,
      margin: const EdgeInsets.only(bottom: 10),
      child: ListTile(
        leading: CircleAvatar(
          child: Icon(
            source.isDirect ? Icons.play_arrow_rounded : Icons.dns_outlined,
            size: 20,
          ),
        ),
        title: Text(source.name, maxLines: 1, overflow: TextOverflow.ellipsis),
        subtitle: Text(
          status == null ? '${source.kindLabel} · ${source.url}' : '$status · ${source.url}',
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: Theme.of(context).textTheme.bodySmall,
        ),
        trailing: IconButton(
          onPressed: () => _remove(source),
          icon: const Icon(Icons.delete_outline_rounded, size: 20),
          tooltip: tr('删除'),
        ),
        onTap: () => _open(source),
      ),
    );
  }
}

/// 添加源的底部面板。
class _AddSourceSheet extends StatefulWidget {
  const _AddSourceSheet();

  @override
  State<_AddSourceSheet> createState() => _AddSourceSheetState();
}

class _AddSourceSheetState extends State<_AddSourceSheet> {
  final _name = TextEditingController();
  final _url = TextEditingController();
  var _kind = _sourceKindCatalog;
  var _checking = false;
  String? _message;

  @override
  void dispose() {
    _name.dispose();
    _url.dispose();
    super.dispose();
  }

  Future<void> _paste() async {
    final data = await Clipboard.getData(Clipboard.kTextPlain);
    final text = data?.text?.trim() ?? '';
    if (text.isEmpty || !mounted) return;
    setState(() {
      _url.text = text;
      if (text.contains('.m3u8') || text.contains('.flv')) {
        _kind = _sourceKindDirect;
      }
    });
  }

  Future<void> _submit() async {
    if (_kind == _sourceKindBantang) {
      Navigator.of(context).pop(
        LiveSource(
          id: DateTime.now().microsecondsSinceEpoch.toString(),
          name: _name.text.trim().isEmpty ? tr('半糖直播') : _name.text.trim(),
          url: _bantangUrl,
          kind: _sourceKindBantang,
        ),
      );
      return;
    }
    final url = _url.text.trim();
    if (url.isEmpty) {
      setState(() => _message = tr('地址不能为空'));
      return;
    }
    setState(() {
      _checking = true;
      _message = null;
    });
    if (_kind == _sourceKindCatalog) {
      final normalized = _normalizeCatalogUrl(url);
      final json = await _getJson('${normalized}json.txt');
      if (!mounted) return;
      if (json == null) {
        setState(() {
          _checking = false;
          _message = tr('这个清单连不上，检查一下地址或网络');
        });
        return;
      }
      final parsed = _parseCatalog(json);
      if (parsed.groups.isEmpty && parsed.channels.isEmpty) {
        setState(() {
          _checking = false;
          _message = tr('连上了，但里面没有识别到频道');
        });
        return;
      }
      final source = LiveSource(
        id: DateTime.now().microsecondsSinceEpoch.toString(),
        name: _name.text.trim().isEmpty
            ? Uri.tryParse(normalized)?.host ?? tr('自定义源')
            : _name.text.trim(),
        url: normalized,
        kind: _sourceKindCatalog,
      );
      if (!mounted) return;
      Navigator.of(context).pop(source);
      return;
    }
    final source = LiveSource(
      id: DateTime.now().microsecondsSinceEpoch.toString(),
      name: _name.text.trim().isEmpty ? tr('直链频道') : _name.text.trim(),
      url: url,
      kind: _sourceKindDirect,
    );
    if (!mounted) return;
    Navigator.of(context).pop(source);
  }

  @override
  Widget build(BuildContext context) {
    final bottom = MediaQuery.of(context).viewInsets.bottom;
    return Padding(
      padding: EdgeInsets.fromLTRB(16, 4, 16, 16 + bottom),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Text(tr('添加直播源'), style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 14),
          SegmentedButton<String>(
            segments: [
              ButtonSegment(value: _sourceKindCatalog, label: Text(tr('频道清单'))),
              ButtonSegment(value: _sourceKindDirect, label: Text(tr('直链'))),
              ButtonSegment(
                value: _sourceKindBantang,
                label: Text(tr('半糖直播')),
              ),
            ],
            selected: {_kind},
            onSelectionChanged: (value) => setState(() {
              _kind = value.first;
              if (_kind == _sourceKindBantang) {
                _url.text = _bantangUrl;
                if (_name.text.trim().isEmpty) _name.text = tr('半糖直播');
              }
            }),
          ),
          const SizedBox(height: 12),
          TextField(
            controller: _name,
            decoration: InputDecoration(
              labelText: tr('名称（可留空）'),
              border: const OutlineInputBorder(),
              isDense: true,
            ),
          ),
          const SizedBox(height: 12),
          TextField(
            controller: _url,
            minLines: 1,
            maxLines: 3,
            keyboardType: TextInputType.url,
            enabled: _kind != _sourceKindBantang,
            decoration: InputDecoration(
              labelText: _kind == _sourceKindBantang
                  ? tr('半糖直播源（无需填写）')
                  : (_kind == _sourceKindCatalog
                        ? tr('清单地址，如 http://xxx/mf/')
                        : tr('播放地址，flv 或 m3u8')),
              border: const OutlineInputBorder(),
              isDense: true,
              suffixIcon: IconButton(
                onPressed: _paste,
                icon: const Icon(Icons.content_paste_rounded, size: 18),
                tooltip: tr('粘贴'),
              ),
            ),
          ),
          if (_message != null) ...[
            const SizedBox(height: 10),
            Text(
              _message!,
              style: Theme.of(context).textTheme.bodySmall,
            ),
          ],
          const SizedBox(height: 16),
          FilledButton(
            onPressed: _checking ? null : _submit,
            child: _checking
                ? const SizedBox(
                    width: 18,
                    height: 18,
                    child: CircularProgressIndicator(strokeWidth: 2),
                  )
                : Text(tr('保存')),
          ),
          const SizedBox(height: 6),
          Text(
            tr('清单会先试连一次再保存；直链直接进播放器；半糖直播不需要填地址。'),
            style: Theme.of(context).textTheme.bodySmall,
            textAlign: TextAlign.center,
          ),
        ],
      ),
    );
  }
}

/// 单个清单源的频道墙：分组切换 + 封面网格。
class LiveChannelsPage extends StatefulWidget {
  const LiveChannelsPage({super.key, required this.source});

  final LiveSource source;

  @override
  State<LiveChannelsPage> createState() => _LiveChannelsPageState();
}

class _LiveChannelsPageState extends State<LiveChannelsPage> {
  List<LiveGroup> _groups = const [];
  LiveGroup? _group;
  List<LiveChannel> _channels = const [];
  var _loading = true;
  String? _error;
  var _bantangRoomType = '1';
  var _bantangPage = 1;
  var _bantangMore = false;

  @override
  void initState() {
    super.initState();
    _load();
  }

  /// 半糖直播：直连它的房间列表接口，分组是公开房/收费房。
  Future<void> _loadBantang({bool append = false}) async {
    setState(() {
      _loading = !append;
      if (append) _bantangMore = true;
      _error = null;
      if (!append) _channels = const <LiveChannel>[];
    });
    final page = await BantangLive.instance
        .rooms(_bantangPage, roomType: _bantangRoomType)
        .timeout(
          const Duration(seconds: 22),
          onTimeout: () => const BantangPage(rooms: [], count: 0, code: 0),
        );
    if (!mounted) return;
    final groups = <LiveGroup>[
      for (final category in BantangLive.categories)
        LiveGroup(
          title: category.$2,
          address: category.$1,
          count: category.$1 == _bantangRoomType && page.count > 0
              ? '${page.count}'
              : '',
        ),
    ];
    setState(() {
      _groups = groups;
      _group = groups.firstWhere(
        (group) => group.address == _bantangRoomType,
        orElse: () => groups.first,
      );
      _channels = <LiveChannel>[
        ..._channels,
        for (final room in page.rooms)
          LiveChannel(
            title: room.name,
            url: '$_bantangRoomPrefix${room.id}',
            image: room.cover,
          ),
      ];
      _loading = false;
      _bantangMore = false;
      _error = _channels.isEmpty
          ? (page.code == 0 && page.rooms.isEmpty
                ? tr('连不上半糖的线路，点右上角刷新重试')
                : tr('这个分组暂时没有直播间'))
          : null;
    });
  }

  Future<void> _load() async {
    if (widget.source.isBantang) {
      _bantangPage = 1;
      return _loadBantang();
    }
    setState(() {
      _loading = true;
      _error = null;
      _channels = const [];
    });
    final base = _normalizeCatalogUrl(widget.source.url);
    final json = await _getJson('${base}json.txt');
    if (!mounted) return;
    final parsed = _parseCatalog(json);
    if (parsed.channels.isNotEmpty) {
      setState(() {
        _groups = parsed.groups;
        _channels = parsed.channels;
        _group = null;
        _loading = false;
      });
      return;
    }
    if (parsed.groups.isEmpty) {
      setState(() {
        _loading = false;
        _error = tr('这个源现在连不上，点重试');
      });
      return;
    }
    final first = parsed.groups.first;
    setState(() {
      _groups = parsed.groups;
      _group = first;
    });
    await _loadGroup(first);
  }

  Future<void> _loadGroup(LiveGroup group) async {
    if (widget.source.isBantang) {
      _bantangPage = 1;
      return _loadBantang();
    }
    setState(() {
      _loading = true;
      _channels = const [];
    });
    final base = _normalizeCatalogUrl(widget.source.url);
    final json = await _getJson('$base${group.address}');
    if (!mounted) return;
    final parsed = _parseCatalog(json);
    setState(() {
      _channels = parsed.channels;
      _loading = false;
      _error = parsed.channels.isEmpty ? tr('这个分组暂时没有频道') : null;
    });
  }

  void _selectGroup(LiveGroup group) {
    if (_group?.address == group.address) return;
    if (widget.source.isBantang) {
      setState(() {
        _group = group;
        _bantangRoomType = group.address;
        _bantangPage = 1;
      });
      _loadBantang();
      return;
    }
    setState(() => _group = group);
    _loadGroup(group);
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: Text(widget.source.name),
        actions: [
          IconButton(
            onPressed: _group == null ? _load : () => _loadGroup(_group!),
            icon: const Icon(Icons.refresh_rounded),
            tooltip: tr('刷新'),
          ),
        ],
      ),
      body: Column(
        children: [
          if (_groups.isNotEmpty && _group != null)
            SizedBox(
              height: 48,
              child: ListView.separated(
                scrollDirection: Axis.horizontal,
                padding: const EdgeInsets.symmetric(
                  horizontal: 12,
                  vertical: 8,
                ),
                itemCount: _groups.length,
                separatorBuilder: (_, _) => const SizedBox(width: 8),
                itemBuilder: (context, index) {
                  final group = _groups[index];
                  return ChoiceChip(
                    label: Text(
                      group.count.isEmpty
                          ? group.title
                          : '${group.title} ${group.count}',
                    ),
                    selected: group.address == _group?.address,
                    onSelected: (_) => _selectGroup(group),
                  );
                },
              ),
            ),
          Expanded(child: _body()),
        ],
      ),
    );
  }

  Widget _body() {
    if (_loading) return const Center(child: CircularProgressIndicator());
    if (_channels.isEmpty) {
      return Center(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Text(_error ?? tr('暂无内容')),
            const SizedBox(height: 12),
            FilledButton(
              onPressed: _group == null ? _load : () => _loadGroup(_group!),
              child: Text(tr('重试')),
            ),
          ],
        ),
      );
    }
    return GridView.builder(
      padding: const EdgeInsets.fromLTRB(12, 4, 12, 24),
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
        crossAxisCount: 3,
        mainAxisSpacing: 12,
        crossAxisSpacing: 10,
        childAspectRatio: 0.66,
      ),
      itemCount: _channels.length + (widget.source.isBantang ? 1 : 0),
      itemBuilder: (context, index) {
        if (index >= _channels.length) {
          return Center(
            child: _bantangMore
                ? const SizedBox(
                    width: 22,
                    height: 22,
                    child: CircularProgressIndicator(strokeWidth: 2),
                  )
                : TextButton(
                    onPressed: () {
                      _bantangPage++;
                      _loadBantang(append: true);
                    },
                    child: Text(tr('加载更多')),
                  ),
          );
        }
        final channel = _channels[index];
        return InkWell(
          borderRadius: BorderRadius.circular(10),
          onTap: () => Navigator.of(context).push(
            MaterialPageRoute<void>(
              builder: (_) =>
                  LivePlayerPage(
                    title: channel.title,
                    url: channel.url,
                    playlist: _channels,
                    index: index,
                  ),
            ),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Expanded(
                child: ClipRRect(
                  borderRadius: BorderRadius.circular(10),
                  child: channel.image.isEmpty
                      ? const ColoredBox(color: Color(0xFF232323))
                      : Image.network(
                          channel.image,
                          fit: BoxFit.cover,
                          headers: const {'User-Agent': _ua},
                          errorBuilder: (_, _, _) =>
                              const ColoredBox(color: Color(0xFF232323)),
                        ),
                ),
              ),
              const SizedBox(height: 4),
              Text(
                channel.title,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: const TextStyle(fontSize: 12),
              ),
            ],
          ),
        );
      },
    );
  }
}

/// 直播播放页：竖屏全屏，上下滑切换上一个/下一个直播间。
class LivePlayerPage extends StatefulWidget {
  const LivePlayerPage({
    super.key,
    required this.title,
    required this.url,
    this.playlist = const <LiveChannel>[],
    this.index = 0,
  });

  final String title;
  final String url;
  final List<LiveChannel> playlist;
  final int index;

  @override
  State<LivePlayerPage> createState() => _LivePlayerPageState();
}

class _LivePlayerPageState extends State<LivePlayerPage> {
  late final Player _player;
  late final VideoController _controller;
  late final PageController _pager;
  late List<LiveChannel> _items;
  late int _current;
  String? _message;
  var _opening = false;
  var _fill = true;
  var _visible = false;
  int? _playingIndex;

  @override
  void initState() {
    super.initState();
    MediaKit.ensureInitialized();
    _player = Player();
    _controller = VideoController(_player);
    _items = widget.playlist.isEmpty
        ? <LiveChannel>[
            LiveChannel(title: widget.title, url: widget.url, image: ''),
          ]
        : widget.playlist;
    _current = widget.index >= 0 && widget.index < _items.length
        ? widget.index
        : 0;
    _pager = PageController(initialPage: _current);
    SystemChrome.setPreferredOrientations(const [
      DeviceOrientation.portraitUp,
      DeviceOrientation.portraitDown,
    ]);
    _open(_items[_current], _current);
  }

  Future<void> _open(LiveChannel channel, int index) async {
    setState(() {
      _message = null;
      _opening = true;
      _visible = false;
    });
    var url = channel.url;
    if (url.startsWith(_bantangRoomPrefix)) {
      final roomId = url.substring(_bantangRoomPrefix.length);
      url = await BantangLive.instance.playUrl(roomId);
      if (!mounted) return;
      if (url.isEmpty) {
        setState(() {
          _opening = false;
          _message = tr('这个房间现在播不了，可能已下播');
        });
        return;
      }
    }
    if (!mounted) return;
    try {
      await _player.open(Media(url, httpHeaders: {'User-Agent': _ua}));
    } catch (_) {
      if (!mounted) return;
      setState(() {
        _opening = false;
        _message = tr('这个频道播不了，可能已下播');
      });
      return;
    }
    if (!mounted) return;
    setState(() {
      _opening = false;
      _visible = true;
      _playingIndex = index;
    });
  }

  void _onPage(int index) {
    if (index == _current) return;
    setState(() => _current = index);
    _open(_items[index], index);
  }

  @override
  void dispose() {
    SystemChrome.setPreferredOrientations(const [
      DeviceOrientation.portraitUp,
      DeviceOrientation.portraitDown,
      DeviceOrientation.landscapeLeft,
      DeviceOrientation.landscapeRight,
    ]);
    _player.dispose();
    _pager.dispose();
    super.dispose();
  }

  Widget _card(LiveChannel item) {
    return Stack(
      fit: StackFit.expand,
      children: [
        const ColoredBox(color: Colors.black),
        if (item.image.isNotEmpty)
          Image.network(
            item.image,
            fit: BoxFit.cover,
            headers: const {'User-Agent': _ua},
            errorBuilder: (_, _, _) => const ColoredBox(color: Colors.black),
          ),
        const DecoratedBox(
          decoration: BoxDecoration(
            gradient: LinearGradient(
              begin: Alignment.topCenter,
              end: Alignment.bottomCenter,
              colors: [Colors.black38, Colors.transparent, Colors.black54],
              stops: [0, 0.5, 1],
            ),
          ),
        ),
      ],
    );
  }

  @override
  Widget build(BuildContext context) {
    final item = _items[_current];
    return Scaffold(
      backgroundColor: Colors.black,
      body: Stack(
        children: [
          NotificationListener<ScrollNotification>(
            onNotification: (notification) {
              if (notification is ScrollStartNotification && _visible) {
                setState(() => _visible = false);
              }
              // 只是点了一下屏幕（手指微动触发了滚动通知、但没换页）：
              // 把画面接回来，别停在一张封面上。
              if (notification is ScrollEndNotification &&
                  !_visible &&
                  !_opening &&
                  _message == null &&
                  _playingIndex == _current) {
                setState(() => _visible = true);
              }
              return false;
            },
            child: PageView.builder(
              scrollDirection: Axis.vertical,
              controller: _pager,
              itemCount: _items.length,
              onPageChanged: _onPage,
              itemBuilder: (context, index) => _card(_items[index]),
            ),
          ),
          Positioned.fill(
            child: IgnorePointer(
              child: AnimatedOpacity(
                opacity: _visible ? 1 : 0,
                duration: const Duration(milliseconds: 160),
                child: Video(
                  controller: _controller,
                  controls: NoVideoControls,
                  fit: _fill ? BoxFit.cover : BoxFit.contain,
                ),
              ),
            ),
          ),
          if (_opening || _message != null)
            Positioned.fill(
              child: IgnorePointer(
                child: Center(
                  child: _message != null
                      ? Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            Text(
                              _message!,
                              style: const TextStyle(color: Colors.white70),
                            ),
                            const SizedBox(height: 14),
                            FilledButton(
                              onPressed: () => _open(_items[_current], _current),
                              child: Text(tr('重试')),
                            ),
                          ],
                        )
                      : const SizedBox(
                          width: 26,
                          height: 26,
                          child: CircularProgressIndicator(strokeWidth: 2),
                        ),
                ),
              ),
            ),
          Positioned(
            left: 0,
            right: 0,
            top: 0,
            child: Container(
              decoration: const BoxDecoration(
                gradient: LinearGradient(
                  begin: Alignment.topCenter,
                  end: Alignment.bottomCenter,
                  colors: [Colors.black54, Colors.transparent],
                ),
              ),
              child: SafeArea(
                bottom: false,
                child: Row(
                  children: [
                    IconButton(
                      onPressed: () => Navigator.of(context).maybePop(),
                      icon: const Icon(Icons.arrow_back_rounded),
                      color: Colors.white,
                    ),
                    Expanded(
                      child: Text(
                        item.title,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: const TextStyle(
                          color: Colors.white,
                          fontWeight: FontWeight.w600,
                        ),
                      ),
                    ),
                    IconButton(
                      onPressed: () => setState(() => _fill = !_fill),
                      icon: Icon(
                        _fill
                            ? Icons.crop_free_rounded
                            : Icons.fullscreen_rounded,
                      ),
                      color: Colors.white,
                      tooltip: _fill ? tr('适应画面') : tr('铺满屏幕'),
                    ),
                    IconButton(
                      onPressed: () => _open(_items[_current], _current),
                      icon: const Icon(Icons.refresh_rounded),
                      color: Colors.white,
                    ),
                  ],
                ),
              ),
            ),
          ),
          Positioned(
            left: 16,
            right: 16,
            bottom: 0,
            child: SafeArea(
              top: false,
              child: Padding(
                padding: const EdgeInsets.only(bottom: 14),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  mainAxisSize: MainAxisSize.min,
                  children: [
                    Text(
                      item.title,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: const TextStyle(
                        color: Colors.white,
                        fontSize: 15,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                    const SizedBox(height: 4),
                    Text(
                      tr('上下滑切换直播间 · 点右上角方框切换铺满/完整'),
                      style: const TextStyle(
                        color: Colors.white38,
                        fontSize: 11,
                      ),
                    ),
                  ],
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }
}
