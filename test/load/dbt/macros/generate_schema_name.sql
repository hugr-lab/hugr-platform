{#- a model's schema is the platform's schema it names (taxi.marts, taxi.staging), not dbt's default
    <target schema>_<schema> -#}
{% macro generate_schema_name(custom_schema_name, node) -%}
    {%- if custom_schema_name is none -%}{{ target.schema }}{%- else -%}{{ custom_schema_name | trim }}{%- endif -%}
{%- endmacro %}
