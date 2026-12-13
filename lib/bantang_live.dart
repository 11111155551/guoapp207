import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'dart:typed_data';

import 'package:crypto/crypto.dart';
import 'package:encrypt/encrypt.dart' as enc;

/// 半糖直播间（直播源）。协议按其 JS 模块 1.2.5 复刻：
/// 请求参数 AES 加密 + 字段顺序混淆、响应解密、游客登录、线路发现。
class BantangRoom {
  const BantangRoom({
    required this.id,
    required this.name,
    required this.cover,
    required this.label,
    required this.online,
  });

  final String id;
  final String name;
  final String cover;
  final String label;
  final String online;
}

class BantangPage {
  const BantangPage({required this.rooms, required this.count, required this.code});

  final List<BantangRoom> rooms;
  final int count;
  final int code;
}

class _Resp {
  const _Resp(this.status, this.body);

  final int status;
  final String body;
}

class BantangLive {
  BantangLive._();

  static final BantangLive instance = BantangLive._();

  static const String _platId = '449';
  static const String _respKey = '433204914B1B8C53EAA43267A3AEE87D';
  static const String _respIv = '433204914B1B8C53';
  static const String _keyAlpha =
      'GHI9+JKLxyz012MNOPYbcRSTUVW8/ABCw3DEZaFXefghijklm7=nopqrsdQtuv456';
  static const String _ua = 'Dart/3.3 (dart:io)';
  static const String _appVersion = '1.2.11';
  static const String _kkEntry = 'https://kk.zzijzn.com:8001/index.php';
  static const String _npmInfo =
      'https://cdn.jsdelivr.net/npm/6vd-pub-api1@latest/info.json';
  static const String _cdnSuffix = '7kv5kqq7k77g.hebeisaixin.com';
  static const List<String> _staticHosts = <String>[
    // 2026-12 实测：只有这条线路的游客登录能通（200 + token），
    // 另外两条长期超时，放前面只会白白等一轮。
    'https://103.44.236.131:8001/',
    'https://211.154.21.150:8020/',
    'https://byapi.h8h4h.com/',
  ];

  static const int _pageSize = 30;
  static const Duration _timeout = Duration(seconds: 10);

  String _token = '';
  String _device = '';
  String _base = '';
  String _cookie = '';
  List<String> _bases = const <String>[];
  int _basesAt = 0;
  bool _discovering = false;

  /// 频道分组：公开房 / 收费房。
  static const List<(String, String)> categories = <(String, String)>[
    ('1', '公开房'),
    ('2', '收费房'),
  ];

  Future<BantangPage> rooms(int page, {String roomType = '1'}) async {
    final parsed = await _apiGet('/api/live/room/list', <String, String>{
      'id': _platId,
      'room_type': roomType,
      'page': '$page',
      'page_size': '$_pageSize',
    });
    if (parsed == null) return const BantangPage(rooms: [], count: 0, code: 0);
    final code = _int(parsed['code'], 100000);
    final data = parsed['data'];
    final rows = <BantangRoom>[];
    var count = 0;
    if (data is Map) {
      count = _int(data['count'], 100000000);
      final list = data['list'];
      if (list is List) {
        for (final row in list) {
          if (row is! Map) continue;
          final id = _str(row['room_id']).isEmpty ? _str(row['id']) : _str(row['room_id']);
          if (!RegExp(r'^\d+$').hasMatch(id)) continue;
          final type = row['type'] ?? row['room_type'];
          rows.add(
            BantangRoom(
              id: id,
              name: _first([_str(row['name']), _str(row['title']), '半糖直播间']),
              cover: _cover(_first([_str(row['cover']), _str(row['pic'])])),
              label: _typeLabel(type),
              online: _first([_str(row['online']), _str(row['view_count'])]),
            ),
          );
        }
      }
    }
    return BantangPage(rooms: rows, count: count, code: code);
  }

  /// 解析房间的播放地址，失败返回空串。
  Future<String> playUrl(String roomId) async {
    if (!RegExp(r'^\d+$').hasMatch(roomId)) return '';
    var result = await _detail(roomId, true);
    var attempts = 0;
    while (result.code != 200 &&
        (result.code == 1003 || result.code == 1077) &&
        attempts < 2) {
      attempts++;
      if (!await _ensureToken(force: true)) break;
      result = await _detail(roomId, attempts != 1);
    }
    if (result.code == 200) {
      final det = result.det;
      if (det['yunceng'] == true) {
        final sid = _str(det['real_room_id']);
        if (RegExp(r'^\d+$').hasMatch(sid)) return _flvUrl(sid);
      }
      final url = _playUrlFromDetail(det);
      if (url.isNotEmpty) return url;
    }
    // 兜底：房间号直连 CDN 的 flv
    return _flvUrl(roomId);
  }

  Future<({int code, Map<String, dynamic> det})> _detail(
    String roomId,
    bool withPlat,
  ) async {
    final extra = <String, String>{'id': roomId};
    if (withPlat) extra['plat_id'] = _platId;
    final parsed = await _apiGet('/api/live/room/detail', extra);
    if (parsed == null) return (code: 0, det: <String, dynamic>{});
    final code = _int(parsed['code'], 100000);
    final data = parsed['data'];
    return (
      code: code,
      det: data is Map ? Map<String, dynamic>.from(data) : <String, dynamic>{},
    );
  }

  String _playUrlFromDetail(Map<String, dynamic> det) {
    final playUrl = _str(det['play_url']);
    final encryptType = _str(det['encrypt_type']).toLowerCase();
    if (playUrl.isEmpty || encryptType == 'agora') return '';
    if (playUrl.startsWith('rtmp://')) return _rtmpToFlv(playUrl);
    if (playUrl.contains('.m3u8')) {
      if (playUrl.contains(':887') ||
          encryptType == 'xnm' ||
          encryptType == 'inter_encrypt') {
        return '';
      }
      return playUrl;
    }
    return RegExp(r'^https?://', caseSensitive: false).hasMatch(playUrl)
        ? playUrl
        : '';
  }

  String _rtmpToFlv(String url) {
    final rest = url.substring(7);
    final slash = rest.indexOf('/');
    if (slash < 0) return '';
    final hostname = rest.substring(0, slash);
    if (hostname != 'hebeisaixin.com' &&
        !hostname.endsWith('.hebeisaixin.com')) {
      return '';
    }
    var path = rest.substring(slash + 1).split('?').first;
    if (path.isEmpty) return '';
    if (!path.endsWith('.flv')) path = '$path.flv';
    return 'http://$hostname/$path';
  }

  String _flvUrl(String sid) => 'http://x.$_cdnSuffix/live/$sid.flv';

  // ---- 请求与登录 ----

  Future<Map<String, dynamic>?> _apiGet(
    String path,
    Map<String, String> extra,
  ) async {
    final first = await _apiOnce(path, extra);
    if (first != null) return first;
    // 会话被拒（1003/1077）时换个游客会话再试一次
    if (!await _ensureToken(force: true)) return null;
    return _apiOnce(path, extra);
  }

  Future<Map<String, dynamic>?> _apiOnce(
    String path,
    Map<String, String> extra,
  ) async {
    if (!await _ensureToken()) return null;
    final query = _signParams();
    query['data'] = _reqEncode(extra);
    final qs = _encodeQuery(query);
    // 上次成功的线路先用：正常情况一条就够，不用把十条都打一遍
    if (_base.isNotEmpty) {
      final hit = await _tryApi(_base, path, qs);
      if (hit != null) return hit;
    }
    final bases = (await _baseOrder(false))
        .where((base) => base != _base)
        .toList();
    final hit = await _race<String>(bases, (base) async {
      final parsed = await _tryApi(base, path, qs);
      return parsed == null ? '' : jsonEncode(parsed);
    });
    if (hit.isEmpty) return null;
    return _decodeObject(hit);
  }

  Future<Map<String, dynamic>?> _tryApi(
    String base,
    String path,
    String qs,
  ) async {
    final r = await _fetch('$base$path?$qs');
    if (r.status < 200 || r.status >= 300 || r.body.isEmpty) return null;
    final parsed = _decodeResponse(r.body);
    if (parsed == null) return null;
    final code = _int(parsed['code'], 100000);
    if (code != 200 && code != 0) return null;
    return parsed;
  }

  Future<bool> _ensureToken({bool force = false}) async {
    if (!force && _token.isNotEmpty && _device.isNotEmpty) return true;
    if (await _loginOnce(force)) return true;
    // 和模块一致：游客会话偶发被拒时换一个设备 ID 再来一轮，别一次判死。
    return _loginOnce(true);
  }

  Future<bool> _loginOnce(bool force) async {
    if (force || _device.isEmpty) _device = _newUuid();
    final body = jsonEncode(<String, String>{
      'data': _reqEncode(<String, String>{
        'source': 'android',
        'pid': '0',
        'device': _device,
      }),
    });
    final query = _encodeQuery(_signParams());
    final bases = await _baseOrder(force);
    final hit = await _race<String>(bases, (base) async {
      final r = await _fetch(
        '$base/api/tourist_login?$query',
        method: 'POST',
        body: body,
        timeout: _timeout,
      );
      if (r.status < 200 || r.status >= 300) return '';
      final parsed = _decodeResponse(r.body);
      if (parsed == null) return '';
      final data = parsed['data'];
      var token = '';
      if (data is Map) {
        token = _first([_str(data['access_token']), _str(data['token'])]);
      } else if (data is String) {
        token = data.trim();
      }
      return token.isEmpty ? '' : '$base\u0000$token';
    });
    if (hit.isEmpty) return false;
    final parts = hit.split('\u0000');
    _base = parts.first;
    _token = parts.length > 1 ? parts[1] : '';
    return _token.isNotEmpty;
  }

  /// 多条线路同时打，谁先给出有效结果用谁。
  Future<String> _race<T>(
    List<T> items,
    Future<String> Function(T item) task,
  ) async {
    if (items.isEmpty) return '';
    final completer = Completer<String>();
    var pending = items.length;
    for (final item in items) {
      unawaited(() async {
        String value;
        try {
          value = await task(item);
        } catch (_) {
          value = '';
        }
        if (value.isNotEmpty) {
          if (!completer.isCompleted) completer.complete(value);
          return;
        }
        pending--;
        if (pending == 0 && !completer.isCompleted) completer.complete('');
      }());
    }
    return completer.future.timeout(
      const Duration(seconds: 16),
      onTimeout: () => '',
    );
  }

  Map<String, String> _signParams() {
    final ts = '${DateTime.now().millisecondsSinceEpoch ~/ 1000}';
    return <String, String>{
      'version': _appVersion,
      'auth': _md5Hex('${ts}kk_baoyu'),
      'once': _md5Hex('${ts}once${_newUuid()}'),
      'auth_timestamp_s': ts,
      'os': 'android',
    };
  }

  Future<List<String>> _baseOrder(bool forceNew) async {
    final out = <String>[];
    final seen = <String>{};
    if (!forceNew && _base.isNotEmpty && seen.add(_base)) out.add(_base);
    // 首次还没有线路表时直接用静态线路开打，发现放后台：
    // 静态里 103 那条是实测能通的，等发现只会白等好几秒。
    if (_bases.isEmpty) {
      unawaited(_discover());
      for (final base in _expandBases(_staticHosts)) {
        if (seen.add(base)) out.add(base);
      }
      return out;
    }
    final known = _bases.isNotEmpty ? _bases : _staticHosts;
    for (final base in _expandBases(known)) {
      if (seen.add(base)) out.add(base);
    }
    // 已有线路表但可能过期，后台再刷一次，不挡这次请求
    if (_bases.isNotEmpty) unawaited(_discover());
    return out;
  }

  Future<void> _discover() async {
    if (_discovering) return;
    final now = DateTime.now().millisecondsSinceEpoch;
    if (_bases.isNotEmpty && now - _basesAt < 600000) return;
    _discovering = true;
    try {
      final results = await Future.wait(<Future<_Resp>>[
        _fetch('$_kkEntry/api/common/domain_config'),
        _fetch(_npmInfo),
      ]);
      final hosts = <String>[];
      for (final r in results) {
        if (r.status >= 200 && r.status < 300) {
          hosts.addAll(_bbsHosts(r.body));
        }
      }
      hosts.addAll(_staticHosts);
      var bases = _expandBases(hosts);
      final hot = bases.where((b) => b.contains('103.44.236.131')).toList();
      final rest = bases.where((b) => !b.contains('103.44.236.131')).toList();
      bases = <String>[...hot, ...rest];
      if (bases.length > 10) bases = bases.sublist(0, 10);
      _bases = bases;
      _basesAt = DateTime.now().millisecondsSinceEpoch;
    } catch (_) {
      // 发现失败就继续用静态线路
    } finally {
      _discovering = false;
    }
  }

  List<String> _bbsHosts(String text) {
    try {
      final plain = _descData(text, '201906xsevMNBG01');
      if (plain.isEmpty) return const <String>[];
      final parsed = jsonDecode(plain);
      if (parsed is! Map) return const <String>[];
      final list = parsed['bbs_site'];
      if (list is! List) return const <String>[];
      return list.map((e) => _str(e)).where((e) => e.isNotEmpty).toList();
    } catch (_) {
      return const <String>[];
    }
  }

  List<String> _expandBases(List<String> hosts) {
    final out = <String>[];
    final seen = <String>{};
    for (final raw in hosts) {
      var h = raw.replaceAll(RegExp(r'\s+'), '');
      while (h.endsWith('/')) {
        h = h.substring(0, h.length - 1);
      }
      if (h.isEmpty || !seen.add(h)) continue;
      out.add(h);
      if (!h.endsWith('/index.php')) out.add('$h/index.php');
    }
    return out;
  }

  String _descData(String s, String seed) {
    final text = s.trim();
    if (text.isEmpty) return '';
    final last = text[text.length - 1];
    final shift = _keyAlpha.indexOf(last);
    if (shift < 0) return '';
    final k = _md5Hex('$seed$last');
    final out = StringBuffer();
    var j = 0;
    for (var i = 0; i < text.length - 1; i++) {
      if (j >= k.length) j = 0;
      final idx = _keyAlpha.indexOf(text[i]);
      if (idx < 0) return '';
      var v = idx - shift - k.codeUnitAt(j);
      while (v < 0) {
        v += 65;
      }
      out.write(_keyAlpha[v % 65]);
      j++;
    }
    try {
      return utf8.decode(base64Decode(base64.normalize(out.toString())));
    } catch (_) {
      return '';
    }
  }

  Future<_Resp> _fetch(
    String url, {
    String method = 'GET',
    String? body,
    Duration? timeout,
  }) async {
    final limit = timeout ?? _timeout;
    final client = HttpClient()
      ..connectionTimeout = limit
      ..badCertificateCallback = ((_, _, _) => true);
    try {
      final request = await client.openUrl(method, Uri.parse(url));
      request.headers.set('User-Agent', _ua);
      request.headers.set('Accept', '*/*');
      request.headers.set('Accept-Language', 'zh-CN,zh;q=0.9,en;q=0.8');
      if (_cookie.isNotEmpty) request.headers.set('Cookie', _cookie);
      if (body != null) {
        request.headers.contentType = ContentType.json;
        request.add(utf8.encode(body));
      }
      final response = await request.close().timeout(limit);
      final cookie = response.headers['set-cookie'];
      if (cookie != null && cookie.isNotEmpty) {
        final first = cookie.first.split(';').first.trim();
        if (first.isNotEmpty) _cookie = first;
      }
      final text = await response
          .transform(utf8.decoder)
          .join()
          .timeout(limit);
      return _Resp(response.statusCode, text);
    } catch (_) {
      return const _Resp(0, '');
    } finally {
      client.close(force: true);
    }
  }

  // ---- 加解密 ----

  String _reqEncode(Map<String, String> obj) {
    final keys = obj.keys.toList();
    final tries = <List<String>>[];
    final seen = <String>{};
    void addPerm(List<String> arr) {
      final joined = arr.join(',');
      if (seen.add(joined)) tries.add(List<String>.of(arr));
    }

    addPerm(keys);
    addPerm(keys.reversed.toList());
    for (var i = 1; i < keys.length; i++) {
      addPerm(<String>[...keys.sublist(i), ...keys.sublist(0, i)]);
    }
    var seed = 1234567;
    double rnd() {
      seed = (seed * 1103515245 + 12345) & 0x7fffffff;
      return seed / 0x7fffffff;
    }

    for (var n = 0; n < 22 && keys.length > 1; n++) {
      final arr = List<String>.of(keys);
      for (var j = arr.length - 1; j > 0; j--) {
        final m = (rnd() * (j + 1)).floor();
        final tmp = arr[j];
        arr[j] = arr[m];
        arr[m] = tmp;
      }
      addPerm(arr);
    }
    for (final perm in tries) {
      final ordered = <String, String>{};
      for (final k in perm) {
        ordered[k] = obj[k] ?? '';
      }
      final base = jsonEncode(ordered);
      for (var sp = 0; sp < 25; sp++) {
        final js = sp == 0 ? base : '${' ' * sp}${base.substring(1)}';
        final sealed = _encryptBase64(js);
        if (!sealed.contains('+')) return sealed;
      }
    }
    return _encryptBase64(jsonEncode(obj));
  }

  String _encryptBase64(String text) {
    final encrypter = enc.Encrypter(
      enc.AES(
        enc.Key.fromUtf8(_respKey),
        mode: enc.AESMode.cbc,
        padding: 'PKCS7',
      ),
    );
    return encrypter
        .encryptBytes(utf8.encode(text), iv: enc.IV.fromUtf8(_respIv))
        .base64;
  }

  Map<String, dynamic>? _decryptText(String clean) {
    final candidates = <String>[
      clean,
      clean.replaceAll(RegExp(r'\s+'), ''),
      clean.replaceAll(' ', '+'),
    ];
    List<int>? sealed;
    for (final candidate in candidates) {
      try {
        final bytes = base64Decode(base64.normalize(candidate));
        if (bytes.isNotEmpty) {
          sealed = bytes;
          break;
        }
      } catch (_) {
        sealed = null;
      }
    }
    if (sealed == null || sealed.isEmpty || sealed.length % 16 != 0) return null;
    final raw = _aesDecryptBytes(sealed, padded: true) ??
        _aesDecryptBytes(sealed, padded: false);
    if (raw == null || raw.isEmpty) return null;
    final direct = _decodeObject(utf8.decode(raw, allowMalformed: true));
    if (direct != null) return direct;
    var end = raw.length;
    while (end > 0 && raw[end - 1] == 0) {
      end--;
    }
    if (end < raw.length) {
      return _decodeObject(utf8.decode(raw.sublist(0, end), allowMalformed: true));
    }
    return null;
  }

  List<int>? _aesDecryptBytes(List<int> sealed, {required bool padded}) {
    try {
      final encrypter = enc.Encrypter(
        enc.AES(
          enc.Key.fromUtf8(_respKey),
          mode: enc.AESMode.cbc,
          padding: padded ? 'PKCS7' : null,
        ),
      );
      return encrypter.decryptBytes(
        enc.Encrypted(Uint8List.fromList(sealed)),
        iv: enc.IV.fromUtf8(_respIv),
      );
    } catch (_) {
      return null;
    }
  }

  Map<String, dynamic>? _decodeObject(String text) {
    try {
      final value = jsonDecode(text);
      return value is Map ? Map<String, dynamic>.from(value) : null;
    } catch (_) {
      return null;
    }
  }

  Map<String, dynamic>? _decodeResponse(String text) {
    final clean = text.trim().replaceAll(RegExp(r'^"+|"+$'), '');
    if (clean.isEmpty) return null;
    if (clean.startsWith('{')) {
      final value = _decodeObject(clean);
      if (value == null) return null;
      final data = value['data'];
      if (data is String && data.trim().isNotEmpty) {
        final inner = _decryptText(data.trim());
        if (inner != null) {
          if (inner.containsKey('code')) return inner;
          return <String, dynamic>{...value, 'data': inner['data'] ?? inner};
        }
      }
      return value;
    }
    return _decryptText(clean);
  }

  // ---- 小工具 ----

  String _encodeQuery(Map<String, String> params) {
    return params.entries
        .map(
          (e) =>
              '${Uri.encodeComponent(e.key)}=${Uri.encodeComponent(e.value)}',
        )
        .join('&');
  }

  String _md5Hex(String text) => md5.convert(utf8.encode(text)).toString();

  String _newUuid() {
    final random = Random.secure();
    final bytes = List<int>.generate(16, (_) => random.nextInt(256));
    bytes[6] = (bytes[6] & 0x0f) | 0x40;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    final hex =
        bytes.map((b) => b.toRadixString(16).padLeft(2, '0')).join();
    return '${hex.substring(0, 8)}-${hex.substring(8, 12)}-'
        '${hex.substring(12, 16)}-${hex.substring(16, 20)}-${hex.substring(20)}';
  }

  String _first(List<String> values) {
    for (final value in values) {
      if (value.trim().isNotEmpty) return value.trim();
    }
    return '';
  }

  String _str(Object? value) => value == null ? '' : '$value';

  int _int(Object? value, int maximum) {
    final text = value == null ? '' : '$value'.trim();
    if (!RegExp(r'^[+-]?\d+$').hasMatch(text)) return 0;
    final number = int.tryParse(text) ?? 0;
    return number >= 0 && number <= maximum ? number : 0;
  }

  String _cover(String raw) {
    final value = raw.trim();
    if (value.isEmpty) return '';
    if (RegExp(r'^https?://', caseSensitive: false).hasMatch(value)) {
      return value;
    }
    if (value.startsWith('//')) return 'https:$value';
    return value;
  }

  String _typeLabel(Object? type) {
    final value = type == null ? 1 : (int.tryParse('$type') ?? 1);
    switch (value) {
      case 2:
        return '收费房';
      case 3:
        return '密码房';
      case 4:
        return '私密房';
      default:
        return '公开房';
    }
  }
}