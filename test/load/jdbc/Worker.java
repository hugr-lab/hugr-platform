import java.io.FileInputStream;
import java.io.InputStream;
import java.net.URI;
import java.net.URLEncoder;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.KeyStore;
import java.security.cert.CertificateFactory;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.Statement;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Map;
import java.util.Properties;
import java.util.Random;
import java.util.TreeMap;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import javax.net.ssl.SSLContext;
import javax.net.ssl.TrustManagerFactory;
import javax.net.ssl.X509TrustManager;

/**
 * Spec 020's JDBC clients: LOAD_USERS virtual users of one principal over acl-clients' driver (jdbc:acl, flow=token),
 * each on a connection of its own - a session on a node - opened again with a fresh token every few minutes, running
 * the classes of LOAD_CLASSES (lines name|weight|rows_min|rows_max|sql, -1 for no bound; {rand:a:b} an integer in
 * [a, b]) for LOAD_SECONDS. It prints a table per class and exits 1 when a statement answered wrong or failed.
 */
public class Worker {
	record Cls(String name, int weight, long min, long max, String sql) {
	}

	record Sample(String cls, boolean ok, long nanos, String detail) {
	}

	static final Pattern RAND = Pattern.compile("\\{rand:(-?\\d+):(-?\\d+)\\}");
	static final Pattern TOKEN = Pattern.compile("eyJ[A-Za-z0-9._-]*");

	static String env(String name) {
		String v = System.getenv(name);
		if (v == null || v.isEmpty()) {
			throw new IllegalArgumentException(name + " is not set");
		}
		return v;
	}

	static String render(String sql, Random r) {
		Matcher m = RAND.matcher(sql);
		StringBuilder out = new StringBuilder();
		while (m.find()) {
			long a = Long.parseLong(m.group(1)), b = Long.parseLong(m.group(2));
			m.appendReplacement(out, Long.toString(a + (long) (r.nextDouble() * (b - a + 1))));
		}
		m.appendTail(out);
		return out.toString();
	}

	static HttpClient http(String caFile) throws Exception {
		KeyStore ks = KeyStore.getInstance(KeyStore.getDefaultType());
		ks.load(null, null);
		try (InputStream in = new FileInputStream(caFile)) {
			int i = 0;
			for (var cert : CertificateFactory.getInstance("X.509").generateCertificates(in)) {
				ks.setCertificateEntry("ca" + i++, cert);
			}
		}
		TrustManagerFactory tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm());
		// the system's roots beside the run's CA: Entra's token endpoint
		tmf.init((KeyStore) null);
		int n = 0;
		for (var tm : tmf.getTrustManagers()) {
			if (tm instanceof X509TrustManager x) {
				for (var cert : x.getAcceptedIssuers()) {
					ks.setCertificateEntry("system" + n++, cert);
				}
			}
		}
		tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm());
		tmf.init(ks);
		SSLContext ssl = SSLContext.getInstance("TLS");
		ssl.init(null, tmf.getTrustManagers(), null);
		return HttpClient.newBuilder().sslContext(ssl).build();
	}

	/** a token by the client credentials flow */
	static String token(HttpClient http, String url, String client, String secret) throws Exception {
		String body = "grant_type=client_credentials&client_id=" + URLEncoder.encode(client, StandardCharsets.UTF_8)
		    + "&client_secret=" + URLEncoder.encode(secret, StandardCharsets.UTF_8);
		String scope = System.getenv("LOAD_TOKEN_SCOPE");
		if (scope != null && !scope.isEmpty()) {
			body += "&scope=" + URLEncoder.encode(scope, StandardCharsets.UTF_8);
		}
		HttpResponse<String> answer = http.send(HttpRequest.newBuilder(URI.create(url))
		    .header("Content-Type", "application/x-www-form-urlencoded")
		    .POST(HttpRequest.BodyPublishers.ofString(body)).build(), HttpResponse.BodyHandlers.ofString());
		Matcher m = Pattern.compile("\"access_token\"\\s*:\\s*\"([^\"]+)\"").matcher(answer.body());
		if (answer.statusCode() != 200 || !m.find()) {
			throw new IllegalStateException("the token endpoint answered " + answer.statusCode());
		}
		return m.group(1);
	}

	static long percentile(List<Long> sorted, double p) {
		if (sorted.isEmpty()) {
			return 0;
		}
		int rank = Math.min(Math.max((int) Math.round(p / 100 * sorted.size()) - 1, 0), sorted.size() - 1);
		return sorted.get(rank);
	}

	public static void main(String[] args) throws Exception {
		String door = env("LOAD_DOOR"), ca = env("LOAD_CA"), tokenUrl = env("LOAD_TOKEN_URL"),
		       client = env("LOAD_CLIENT");
		String secret = Files.readString(Path.of(env("LOAD_SECRET_FILE"))).trim();
		int users = Integer.parseInt(env("LOAD_USERS"));
		long deadline = System.nanoTime() + Long.parseLong(env("LOAD_SECONDS")) * 1_000_000_000L;
		List<Cls> classes = new ArrayList<>();
		for (String line : Files.readAllLines(Path.of(env("LOAD_CLASSES")))) {
			if (line.isBlank()) {
				continue;
			}
			String[] f = line.split("\\|", 5);
			classes.add(new Cls(f[0], Integer.parseInt(f[1]), Long.parseLong(f[2]), Long.parseLong(f[3]), f[4]));
		}
		int total = classes.stream().mapToInt(Cls::weight).sum();
		HttpClient http = http(ca);
		List<Sample> samples = new CopyOnWriteArrayList<>();
		Map<String, Integer> reconnects = new ConcurrentHashMap<>();
		List<Thread> threads = new ArrayList<>();
		for (int u = 0; u < users; u++) {
			final int seed = u;
			threads.add(Thread.ofPlatform().start(() -> {
				Random r = new Random(System.nanoTime() + seed);
				Connection conn = null;
				long opened = 0;
				while (System.nanoTime() < deadline) {
					Cls cls = classes.get(0);
					for (int pick = r.nextInt(total), i = 0; i < classes.size(); i++) {
						pick -= classes.get(i).weight();
						if (pick < 0) {
							cls = classes.get(i);
							break;
						}
					}
					long started = System.nanoTime();
					try {
						// the door checks the token when the connection is made: a connection is opened again with a
						// fresh one before the IdP's token (5 minutes) runs out
						if (conn == null || System.nanoTime() - opened > 240_000_000_000L) {
							if (conn != null) {
								conn.close();
								reconnects.merge("reconnects", 1, Integer::sum);
							}
							Properties props = new Properties();
							props.setProperty("flow", "token");
							props.setProperty("token", token(http, tokenUrl, client, secret));
							props.setProperty("tlsRootCerts", ca);
							props.setProperty("discovery", "false");
							conn = DriverManager.getConnection("jdbc:acl://" + door, props);
							opened = System.nanoTime();
							started = System.nanoTime();
						}
						long rows = 0;
						try (Statement st = conn.createStatement(); ResultSet rs = st.executeQuery(render(cls.sql(), r))) {
							while (rs.next()) {
								rows++;
							}
						}
						boolean ok = (cls.min() < 0 || rows >= cls.min()) && (cls.max() < 0 || rows <= cls.max());
						samples.add(new Sample(cls.name(), ok, System.nanoTime() - started,
						    ok ? "" : rows + " rows, outside [" + cls.min() + ", " + cls.max() + "]"));
					} catch (Exception e) {
						String msg = TOKEN.matcher(String.valueOf(e.getMessage())).replaceAll("<token>");
						samples.add(new Sample(cls.name(), false, System.nanoTime() - started,
						    msg.length() > 200 ? msg.substring(0, 200) : msg));
						try {
							if (conn != null) {
								conn.close();
							}
						} catch (Exception ignored) {
						}
						conn = null;
					}
					try {
						Thread.sleep(200);
					} catch (InterruptedException e) {
						return;
					}
				}
				try {
					if (conn != null) {
						conn.close(); // the session closes with it (acl-jdbc 0.1.2, acl-clients spec 017: CloseSession on close)
					}
				} catch (Exception ignored) {
				}
			}));
		}
		for (Thread t : threads) {
			t.join();
		}
		Map<String, List<Sample>> by = new TreeMap<>();
		for (Sample s : samples) {
			by.computeIfAbsent(s.cls(), k -> new ArrayList<>()).add(s);
		}
		int failures = 0;
		System.out.printf("%-22s %7s %5s %5s %9s %9s %9s%n", "jdbc class", "count", "ok", "fail", "p50 ms", "p95 ms", "p99 ms");
		for (var e : by.entrySet()) {
			List<Long> ok = new ArrayList<>();
			List<String> details = new ArrayList<>();
			int fail = 0;
			for (Sample s : e.getValue()) {
				if (s.ok()) {
					ok.add(s.nanos() / 1000);
				} else {
					fail++;
					if (details.size() < 5) {
						details.add(s.detail());
					}
				}
			}
			Collections.sort(ok);
			failures += fail;
			System.out.printf("%-22s %7d %5d %5d %9.1f %9.1f %9.1f%n", e.getKey(), e.getValue().size(), ok.size(), fail,
			    percentile(ok, 50) / 1000.0, percentile(ok, 95) / 1000.0, percentile(ok, 99) / 1000.0);
			for (String d : details) {
				System.out.println("    " + d);
			}
		}
		System.out.printf("jdbc users %d, connections opened again %d%n", users, reconnects.getOrDefault("reconnects", 0));
		if (failures > 0) {
			System.out.println(failures + " JDBC statements answered wrong or failed");
			System.exit(1);
		}
	}
}
