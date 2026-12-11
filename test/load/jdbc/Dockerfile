# The load test's JDBC clients (spec 020): acl-clients' driver, as a person's tool loads it, and a worker of virtual
# users over it - run as a Job in the namespace load
FROM eclipse-temurin:21-jdk
ARG ACL_JDBC_VERSION=0.1.1
ADD --chmod=644 --checksum=sha256:6d72431974ebe66f94dc3b28d13b3e91ea26b91c96c61b3b43e1c17555791979 \
    https://github.com/hugr-lab/acl-clients/releases/download/v${ACL_JDBC_VERSION}/acl-jdbc-${ACL_JDBC_VERSION}-all.jar \
    /opt/acl-jdbc.jar
COPY Worker.java /opt/src/Worker.java
RUN javac -cp /opt/acl-jdbc.jar -d /opt/classes /opt/src/Worker.java
USER 10001
# Arrow's memory reads java.nio's buffers
ENTRYPOINT ["java", "--add-opens=java.base/java.nio=ALL-UNNAMED", "-cp", "/opt/acl-jdbc.jar:/opt/classes", "Worker"]
